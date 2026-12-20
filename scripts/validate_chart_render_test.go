package main

import (
	"strings"
	"testing"
)

const validRenderedChart = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: release-broker
  namespace: example
spec:
  template:
    spec:
      serviceAccountName: release-broker
      containers:
        - name: broker
          env:
            - name: BROKER_DEPLOYMENT_NAME
              value: release-broker
            - name: TOKEN_SECRET_NAME
              value: state-secret
      volumes:
        - name: client-credentials
          secret:
            secretName: client-secret
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: release-broker
  namespace: example
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    resourceNames: ["state-secret"]
    verbs: ["get", "update"]
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["create"]
  - apiGroups: ["apps"]
    resources: ["deployments"]
    resourceNames: ["release-broker"]
    verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: release-broker
  namespace: example
subjects:
  - kind: ServiceAccount
    name: release-broker
    namespace: example
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: release-broker
`

func TestValidateRenderedChart(t *testing.T) {
	if err := validateRenderedChart([]byte(validRenderedChart), "example"); err != nil {
		t.Fatalf("valid render was rejected: %v", err)
	}
}

func TestValidateRenderedChartRejectsRenderedRuntimeSecret(t *testing.T) {
	manifest := validRenderedChart + `---
apiVersion: v1
kind: Secret
metadata:
  name: state-secret
  namespace: example
type: Opaque
`
	if err := validateRenderedChart([]byte(manifest), "example"); err == nil {
		t.Fatal("rendered runtime state Secret was accepted")
	}
}

func TestValidateRenderedChartRejectsInvalidRBACAndEnvironmentWiring(t *testing.T) {
	tests := []struct {
		name    string
		old     string
		replace string
	}{
		{name: "deployment env mismatch", old: "value: release-broker", replace: "value: other-broker"},
		{name: "client and state Secret are mixed", old: "secretName: client-secret", replace: "secretName: state-secret"},
		{name: "state Secret write privilege widened", old: `verbs: ["get", "update"]`, replace: `verbs: ["get", "update", "patch"]`},
		{name: "Deployment resource scope widened", old: `resourceNames: ["release-broker"]`, replace: `resourceNames: ["other"]`},
		{name: "create rule gained resourceNames", old: "resources: [\"secrets\"]\n    verbs: [\"create\"]", replace: "resources: [\"secrets\"]\n    resourceNames: [\"state-secret\"]\n    verbs: [\"create\"]"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manifest := strings.Replace(validRenderedChart, test.old, test.replace, 1)
			if manifest == validRenderedChart {
				t.Fatal("invalid test fixture did not change")
			}
			if err := validateRenderedChart([]byte(manifest), "example"); err == nil {
				t.Fatal("invalid render was accepted")
			}
		})
	}
}
