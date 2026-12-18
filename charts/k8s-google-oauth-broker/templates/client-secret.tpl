{{- if and (ne .Values.googleOAuth.clientId "") (ne .Values.googleOAuth.clientSecret "") }}
apiVersion: v1
kind: Secret
metadata:
  name: {{ include "k8s-google-oauth-broker.clientSecretName" . }}
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
type: Opaque
stringData:
  clientId: {{ .Values.googleOAuth.clientId | quote }}
  clientSecret: {{ .Values.googleOAuth.clientSecret | quote }}
{{- end }}
