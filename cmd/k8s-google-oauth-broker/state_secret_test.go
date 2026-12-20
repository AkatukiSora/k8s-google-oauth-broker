package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func TestInitializeStateSecretCreatesEmptyOwnedSecret(t *testing.T) {
	deployment := stateTestDeployment()
	client := fake.NewClientset(deployment)

	err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, "state")
	if err != nil {
		t.Fatal(err)
	}

	secret, err := client.CoreV1().Secrets(deployment.Namespace).Get(context.Background(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if secret.Type != corev1.SecretTypeOpaque || len(secret.Data) != 0 || len(secret.Labels) != 0 || len(secret.Annotations) != 0 {
		t.Fatalf("created Secret is not an untracked empty Opaque Secret: type=%q data entries=%d labels=%v annotations=%v", secret.Type, len(secret.Data), secret.Labels, secret.Annotations)
	}
	if len(secret.OwnerReferences) != 1 {
		t.Fatalf("created Secret has %d owner references; want one", len(secret.OwnerReferences))
	}
	owner := secret.OwnerReferences[0]
	if owner.APIVersion != "apps/v1" || owner.Kind != "Deployment" || owner.Name != deployment.Name || owner.UID != deployment.UID || owner.Controller == nil || *owner.Controller || owner.BlockOwnerDeletion == nil || *owner.BlockOwnerDeletion {
		t.Fatalf("created Secret has incorrect Deployment owner reference: %#v", owner)
	}
}

func TestInitializeStateSecretPreservesOwnedSecret(t *testing.T) {
	deployment := stateTestDeployment()
	secret := stateOwnedSecret(deployment)
	secret.UID = "secret-uid"
	secret.ResourceVersion = "17"
	secret.Data = map[string][]byte{"token.json": []byte("existing-state"), "pending.json": []byte("pending-state")}
	client := fake.NewClientset(deployment, secret)

	err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, secret.Name)
	if err != nil {
		t.Fatal(err)
	}

	got, err := client.CoreV1().Secrets(deployment.Namespace).Get(context.Background(), secret.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != secret.UID || got.ResourceVersion != secret.ResourceVersion || !reflect.DeepEqual(got.Data, secret.Data) {
		t.Fatalf("existing state Secret was changed: got UID=%q resourceVersion=%q data=%v", got.UID, got.ResourceVersion, got.Data)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("existing Secret path made a write action: %s %s", action.GetVerb(), action.GetResource().Resource)
		}
	}
}

func TestInitializeStateSecretRejectsConflictsWithoutWriting(t *testing.T) {
	deployment := stateTestDeployment()
	tests := []struct {
		name   string
		mutate func(*corev1.Secret)
	}{
		{name: "unowned", mutate: func(secret *corev1.Secret) { secret.OwnerReferences = nil }},
		{name: "different owner", mutate: func(secret *corev1.Secret) { secret.OwnerReferences[0].Name = "other" }},
		{name: "old Deployment UID", mutate: func(secret *corev1.Secret) { secret.OwnerReferences[0].UID = "old-uid" }},
		{name: "terminating", mutate: func(secret *corev1.Secret) { now := metav1.NewTime(time.Now()); secret.DeletionTimestamp = &now }},
		{name: "immutable", mutate: func(secret *corev1.Secret) { secret.Immutable = ptr.To(true) }},
		{name: "different type", mutate: func(secret *corev1.Secret) { secret.Type = corev1.SecretTypeTLS }},
		{name: "Argo tracking ID", mutate: func(secret *corev1.Secret) {
			secret.Annotations = map[string]string{"argocd.argoproj.io/tracking-id": "app:/Secret:example/state"}
		}},
		{name: "Argo installation ID", mutate: func(secret *corev1.Secret) {
			secret.Annotations = map[string]string{"argocd.argoproj.io/installation-id": "argo"}
		}},
		{name: "Argo instance label", mutate: func(secret *corev1.Secret) { secret.Labels = map[string]string{"app.kubernetes.io/instance": "broker"} }},
		{name: "multiple owners", mutate: func(secret *corev1.Secret) {
			secret.OwnerReferences = append(secret.OwnerReferences, secret.OwnerReferences[0])
		}},
		{name: "controller owner", mutate: func(secret *corev1.Secret) { secret.OwnerReferences[0].Controller = ptr.To(true) }},
		{name: "blocking owner", mutate: func(secret *corev1.Secret) { secret.OwnerReferences[0].BlockOwnerDeletion = ptr.To(true) }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			secret := stateOwnedSecret(deployment)
			test.mutate(secret)
			client := fake.NewClientset(deployment, secret)

			err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, secret.Name)
			if err == nil {
				t.Fatal("conflicting state Secret was accepted")
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "get" {
					t.Fatalf("conflict path made a write action: %s %s", action.GetVerb(), action.GetResource().Resource)
				}
			}
		})
	}
}

func TestInitializeStateSecretRereadsAfterAlreadyExists(t *testing.T) {
	deployment := stateTestDeployment()
	secret := stateOwnedSecret(deployment)
	client := fake.NewClientset(deployment)
	secretGets := 0
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		secretGets++
		if secretGets == 1 {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, secret.Name)
		}
		return true, secret, nil
	})
	client.PrependReactor("create", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, secret.Name)
	})

	err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, secret.Name)
	if err != nil {
		t.Fatal(err)
	}
	if secretGets != 2 {
		t.Fatalf("state Secret was read %d times after a create race; want initial read and one retry", secretGets)
	}
}

func TestInitializeStateSecretReturnsSafeDeploymentError(t *testing.T) {
	deployment := stateTestDeployment()
	tests := []struct {
		name string
		err  error
	}{
		{name: "not found", err: apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "deployments"}, deployment.Name)},
		{name: "forbidden", err: apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, deployment.Name, errors.New("sensitive-test-marker"))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := fake.NewClientset()
			client.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, test.err
			})

			err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, "state")
			if err == nil || strings.Contains(err.Error(), "sensitive-test-marker") {
				t.Fatalf("Deployment lookup returned an unsafe error: %v", err)
			}
			for _, action := range client.Actions() {
				if action.GetResource().Resource == "secrets" {
					t.Fatalf("state Secret was accessed before Deployment lookup succeeded: %s", action.GetVerb())
				}
			}
		})
	}
}

func TestInitializeStateSecretRejectsDeletingDeploymentBeforeSecretAccess(t *testing.T) {
	deployment := stateTestDeployment()
	now := metav1.NewTime(time.Now())
	deployment.DeletionTimestamp = &now
	client := fake.NewClientset(deployment)

	err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, "state")
	if err == nil {
		t.Fatal("deleting Deployment was accepted")
	}
	for _, action := range client.Actions() {
		if action.GetResource().Resource == "secrets" {
			t.Fatalf("state Secret was accessed while Deployment was deleting: %s", action.GetVerb())
		}
	}
}

func TestInitializeStateSecretDoesNotCreateAfterSecretReadFailure(t *testing.T) {
	deployment := stateTestDeployment()
	client := fake.NewClientset(deployment)
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "state", errors.New("sensitive-test-marker"))
	})

	err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(deployment.Namespace), client.CoreV1().Secrets(deployment.Namespace), deployment.Namespace, deployment.Name, "state")
	if err == nil || strings.Contains(err.Error(), "sensitive-test-marker") {
		t.Fatalf("Secret read failure returned an unsafe error: %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetResource().Resource == "secrets" && action.GetVerb() != "get" {
			t.Fatalf("Secret read failure triggered a write: %s", action.GetVerb())
		}
	}
}

func stateTestDeployment() *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "broker", Namespace: "example", UID: "deployment-uid"}}
}

func stateOwnedSecret(deployment *appsv1.Deployment) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "state", Namespace: deployment.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: deployment.Name, UID: deployment.UID,
				Controller: ptr.To(false), BlockOwnerDeletion: ptr.To(false),
			}},
		},
		Type: corev1.SecretTypeOpaque,
	}
}
