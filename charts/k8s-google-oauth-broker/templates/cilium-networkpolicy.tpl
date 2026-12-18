{{- if .Values.cilium.enabled }}
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: {{ include "k8s-google-oauth-broker.fullname" . }}
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
spec:
  endpointSelector:
    matchLabels:
      "k8s:app.kubernetes.io/name": {{ include "k8s-google-oauth-broker.name" . | quote }}
      "k8s:app.kubernetes.io/instance": {{ .Release.Name | quote }}
  ingress:
    - fromEndpoints:
        - matchLabels:
            {{- include "k8s-google-oauth-broker.ciliumSelector" (dict "namespaceSelector" .Values.cilium.internal.namespaceSelector "podSelector" .Values.cilium.internal.podSelector) | nindent 12 }}
      toPorts:
        - ports:
            - port: "8792"
              protocol: TCP
    - fromEndpoints:
        - matchLabels:
            {{- include "k8s-google-oauth-broker.ciliumSelector" (dict "namespaceSelector" .Values.cilium.callback.namespaceSelector "podSelector" .Values.cilium.callback.podSelector) | nindent 12 }}
      toPorts:
        - ports:
            - port: "8794"
              protocol: TCP
  egress:
    - toEndpoints:
        - matchLabels:
            {{- include "k8s-google-oauth-broker.ciliumSelector" (dict "namespaceSelector" .Values.cilium.dns.namespaceSelector "podSelector" .Values.cilium.dns.podSelector) | nindent 12 }}
      toPorts:
        - ports:
            - port: "53"
              protocol: ANY
          rules:
            dns:
              - matchPattern: "*"
    - toFQDNs:
        - matchName: accounts.google.com
        - matchName: oauth2.googleapis.com
      toPorts:
        - ports:
            - port: "443"
              protocol: TCP
    - toEntities:
        - kube-apiserver
      toPorts:
        - ports:
            - port: "443"
              protocol: TCP
            - port: "6443"
              protocol: TCP
{{- end }}
