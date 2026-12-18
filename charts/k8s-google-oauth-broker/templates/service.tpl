apiVersion: v1
kind: Service
metadata:
  name: {{ include "k8s-google-oauth-broker.fullname" . }}-internal
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
spec:
  type: ClusterIP
  ports:
    - name: internal
      port: 8792
      targetPort: internal
      protocol: TCP
  selector:
    {{- include "k8s-google-oauth-broker.selectorLabels" . | nindent 4 }}
---
apiVersion: v1
kind: Service
metadata:
  name: {{ include "k8s-google-oauth-broker.fullname" . }}-callback
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
spec:
  type: ClusterIP
  ports:
    - name: callback
      port: 8794
      targetPort: callback
      protocol: TCP
  selector:
    {{- include "k8s-google-oauth-broker.selectorLabels" . | nindent 4 }}
