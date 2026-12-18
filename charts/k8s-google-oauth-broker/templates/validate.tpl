{{- $clientID := .Values.googleOAuth.clientId -}}
{{- $clientSecret := .Values.googleOAuth.clientSecret -}}
{{- $existingSecret := .Values.googleOAuth.existingSecret.name -}}
{{- $hasDirect := and (ne $clientID "") (ne $clientSecret "") -}}
{{- if and $hasDirect (ne $existingSecret "") -}}
{{- fail "set either googleOAuth.clientId/clientSecret or googleOAuth.existingSecret.name, not both" -}}
{{- end -}}
{{- if not (or $hasDirect (ne $existingSecret "")) -}}
{{- fail "client credentials are required: set both direct values or googleOAuth.existingSecret.name" -}}
{{- end -}}
{{- if or (and (ne $clientID "") (eq $clientSecret "")) (and (eq $clientID "") (ne $clientSecret "")) -}}
{{- fail "googleOAuth.clientId and googleOAuth.clientSecret must be set together" -}}
{{- end -}}
{{- if eq .Values.tokenSecret.name "" -}}
{{- fail "tokenSecret.name is required; create the runtime Secret outside this chart" -}}
{{- end -}}
{{- if eq .Values.tokenSecret.name (include "k8s-google-oauth-broker.clientSecretName" .) -}}
{{- fail "tokenSecret.name must be different from the client credential Secret name" -}}
{{- end -}}
{{- if and .Values.networkPolicy.enabled .Values.cilium.enabled -}}
{{- fail "enable only one policy mode: networkPolicy.enabled or cilium.enabled" -}}
{{- end -}}
