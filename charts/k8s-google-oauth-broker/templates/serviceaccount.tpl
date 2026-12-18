apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ include "k8s-google-oauth-broker.serviceAccountName" . }}
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
  {{- with .Values.serviceAccount.annotations }}
  annotations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
automountServiceAccountToken: {{ .Values.serviceAccount.automountServiceAccountToken }}
