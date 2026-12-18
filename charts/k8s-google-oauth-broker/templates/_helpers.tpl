{{- define "k8s-google-oauth-broker.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "k8s-google-oauth-broker.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 54 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 54 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 54 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "k8s-google-oauth-broker.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" | quote }}
app.kubernetes.io/name: {{ include "k8s-google-oauth-broker.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/version: {{ .Chart.AppVersion | replace "+" "_" | trunc 63 | trimAll "-._" | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
{{- end -}}

{{- define "k8s-google-oauth-broker.selectorLabels" -}}
app.kubernetes.io/name: {{ include "k8s-google-oauth-broker.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{- define "k8s-google-oauth-broker.serviceAccountName" -}}
{{- default (include "k8s-google-oauth-broker.fullname" .) .Values.serviceAccount.name -}}
{{- end -}}

{{- define "k8s-google-oauth-broker.clientSecretName" -}}
{{- if .Values.googleOAuth.existingSecret.name -}}
{{- .Values.googleOAuth.existingSecret.name -}}
{{- else -}}
{{- printf "%s-client" (include "k8s-google-oauth-broker.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "k8s-google-oauth-broker.ciliumSelector" -}}
{{- range $key, $value := .namespaceSelector.matchLabels }}
{{ printf "io.cilium.k8s.namespace.labels.%s" $key | quote }}: {{ $value | quote }}
{{- end }}
{{- range $key, $value := .podSelector.matchLabels }}
{{ printf "k8s:%s" $key | quote }}: {{ $value | quote }}
{{- end -}}
{{- end -}}
