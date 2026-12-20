package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kube "k8s.io/apimachinery/pkg/util/yaml"
)

func validateRenderedChart(manifest []byte, namespace string) error {
	var deployment *appsv1.Deployment
	var role *rbacv1.Role
	var binding *rbacv1.RoleBinding
	var renderedSecretNames []string
	reader := kube.NewYAMLReader(bufio.NewReader(bytes.NewReader(manifest)))
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read rendered YAML: %w", err)
		}
		if len(bytes.TrimSpace(document)) == 0 {
			continue
		}
		data, err := kube.ToJSON(document)
		if err != nil {
			return fmt.Errorf("decode rendered YAML: %w", err)
		}
		var header struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(data, &header); err != nil {
			return fmt.Errorf("decode rendered resource kind: %w", err)
		}
		switch header.Kind {
		case "Deployment":
			if deployment != nil {
				return errors.New("rendered chart has multiple Deployments")
			}
			deployment = new(appsv1.Deployment)
			err = json.Unmarshal(data, deployment)
		case "Role":
			if role != nil {
				return errors.New("rendered chart has multiple Roles")
			}
			role = new(rbacv1.Role)
			err = json.Unmarshal(data, role)
		case "RoleBinding":
			if binding != nil {
				return errors.New("rendered chart has multiple RoleBindings")
			}
			binding = new(rbacv1.RoleBinding)
			err = json.Unmarshal(data, binding)
		case "Secret":
			var secret corev1.Secret
			err = json.Unmarshal(data, &secret)
			renderedSecretNames = append(renderedSecretNames, secret.Name)
		}
		if err != nil {
			return fmt.Errorf("decode rendered %s: %w", header.Kind, err)
		}
	}
	if deployment == nil || role == nil || binding == nil {
		return errors.New("rendered chart is missing its Deployment, Role, or RoleBinding")
	}
	if namespace == "" || deployment.Namespace != "" && deployment.Namespace != namespace || role.Namespace != "" && role.Namespace != namespace || binding.Namespace != "" && binding.Namespace != namespace {
		return errors.New("rendered resources do not match the release namespace")
	}

	deploymentName, hasDeploymentName := deploymentEnv(*deployment, "BROKER_DEPLOYMENT_NAME")
	tokenSecretName, hasTokenSecretName := deploymentEnv(*deployment, "TOKEN_SECRET_NAME")
	if deployment.Name == "" || !hasDeploymentName || deploymentName != deployment.Name || !hasTokenSecretName || tokenSecretName == "" {
		return errors.New("Deployment environment does not identify its own name and token Secret")
	}
	for _, name := range renderedSecretNames {
		if name == tokenSecretName {
			return errors.New("chart renders the runtime state Secret")
		}
	}
	clientSecretVolumes := 0
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if volume.Secret != nil {
			clientSecretVolumes++
			if volume.Secret.SecretName == tokenSecretName {
				return errors.New("client credential volume references the token Secret")
			}
		}
	}
	if clientSecretVolumes != 1 {
		return errors.New("Deployment must mount one separate client credential Secret")
	}

	if role.Name == "" || !validRoleRules(role.Rules, tokenSecretName, deployment.Name) {
		return errors.New("Role does not match the required Secret and Deployment permissions")
	}
	if binding.RoleRef.APIGroup != rbacv1.GroupName || binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != role.Name || len(binding.Subjects) != 1 {
		return errors.New("RoleBinding does not reference the rendered Role")
	}
	serviceAccount := deployment.Spec.Template.Spec.ServiceAccountName
	subject := binding.Subjects[0]
	if serviceAccount == "" || subject.Kind != "ServiceAccount" || subject.Name != serviceAccount || subject.Namespace != namespace {
		return errors.New("RoleBinding does not target the Deployment ServiceAccount")
	}
	return nil
}

func deploymentEnv(deployment appsv1.Deployment, name string) (string, bool) {
	var value string
	found := false
	for _, container := range deployment.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == name {
				if found || env.ValueFrom != nil {
					return "", false
				}
				value, found = env.Value, true
			}
		}
	}
	return value, found
}

func validRoleRules(rules []rbacv1.PolicyRule, tokenSecretName, deploymentName string) bool {
	if len(rules) != 3 {
		return false
	}
	stateRule, createRule, deploymentRule := false, false, false
	for _, rule := range rules {
		switch {
		case sameStrings(rule.APIGroups, []string{""}) && sameStrings(rule.Resources, []string{"secrets"}) && sameStrings(rule.ResourceNames, []string{tokenSecretName}) && sameStrings(rule.Verbs, []string{"get", "update"}) && len(rule.NonResourceURLs) == 0:
			if stateRule {
				return false
			}
			stateRule = true
		case sameStrings(rule.APIGroups, []string{""}) && sameStrings(rule.Resources, []string{"secrets"}) && len(rule.ResourceNames) == 0 && sameStrings(rule.Verbs, []string{"create"}) && len(rule.NonResourceURLs) == 0:
			if createRule {
				return false
			}
			createRule = true
		case sameStrings(rule.APIGroups, []string{"apps"}) && sameStrings(rule.Resources, []string{"deployments"}) && sameStrings(rule.ResourceNames, []string{deploymentName}) && sameStrings(rule.Verbs, []string{"get"}) && len(rule.NonResourceURLs) == 0:
			if deploymentRule {
				return false
			}
			deploymentRule = true
		default:
			return false
		}
	}
	return stateRule && createRule && deploymentRule
}

func sameStrings(actual, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	remaining := make(map[string]int, len(expected))
	for _, value := range expected {
		remaining[value]++
	}
	for _, value := range actual {
		if remaining[value] == 0 {
			return false
		}
		remaining[value]--
	}
	return true
}

func main() {
	if len(os.Args) < 4 || os.Args[1] != "--namespace" {
		fmt.Fprintln(os.Stderr, "usage: validate_chart_render --namespace <name> <manifest.yaml> [manifest.yaml ...]")
		os.Exit(2)
	}
	namespace := os.Args[2]
	for _, path := range os.Args[3:] {
		manifest, err := os.ReadFile(path)
		if err == nil {
			err = validateRenderedChart(manifest, namespace)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, path+":", err)
			os.Exit(1)
		}
	}
}
