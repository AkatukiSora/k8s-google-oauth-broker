package main

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1client "k8s.io/client-go/kubernetes/typed/apps/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/utils/ptr"
)

const startupAPITimeout = 30 * time.Second

func initializeStateSecret(parent context.Context, deployments appsv1client.DeploymentInterface, secrets corev1client.SecretInterface, namespace, deploymentName, secretName string) error {
	ctx, cancel := context.WithTimeout(parent, startupAPITimeout)
	defer cancel()

	deployment, err := deployments.Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil || deployment == nil || deployment.Name != deploymentName || deployment.Namespace != namespace || deployment.UID == "" || deployment.DeletionTimestamp != nil {
		return errors.New("broker Deployment is unavailable")
	}
	owner := metav1.OwnerReference{
		APIVersion: "apps/v1", Kind: "Deployment", Name: deployment.Name, UID: deployment.UID,
		Controller: ptr.To(false), BlockOwnerDeletion: ptr.To(false),
	}
	secret, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		if validStateSecret(secret, namespace, secretName, owner) {
			return nil
		}
		return errors.New("state Secret ownership conflict")
	}
	if !apierrors.IsNotFound(err) {
		return errors.New("state Secret is unavailable")
	}

	created, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: secretName, Namespace: namespace,
			OwnerReferences: []metav1.OwnerReference{owner},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{},
	}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		created, err = secrets.Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return errors.New("state Secret is unavailable")
		}
		if validStateSecret(created, namespace, secretName, owner) {
			return nil
		}
		return errors.New("state Secret ownership conflict")
	}
	if err != nil || created == nil || !validStateSecret(created, namespace, secretName, owner) || len(created.Data) != 0 {
		return errors.New("state Secret creation failed")
	}
	return nil
}

func validStateSecret(secret *corev1.Secret, namespace, name string, owner metav1.OwnerReference) bool {
	if secret == nil || secret.Name != name || secret.Namespace != namespace || secret.Type != corev1.SecretTypeOpaque || secret.DeletionTimestamp != nil || secret.Immutable != nil && *secret.Immutable {
		return false
	}
	if _, found := secret.Annotations["argocd.argoproj.io/tracking-id"]; found {
		return false
	}
	if _, found := secret.Annotations["argocd.argoproj.io/installation-id"]; found {
		return false
	}
	if _, found := secret.Labels["app.kubernetes.io/instance"]; found {
		return false
	}
	if len(secret.OwnerReferences) != 1 {
		return false
	}
	current := secret.OwnerReferences[0]
	return current.APIVersion == owner.APIVersion && current.Kind == owner.Kind && current.Name == owner.Name && current.UID == owner.UID && current.Controller != nil && !*current.Controller && current.BlockOwnerDeletion != nil && !*current.BlockOwnerDeletion
}
