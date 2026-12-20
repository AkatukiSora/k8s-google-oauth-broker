apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "k8s-google-oauth-broker.fullname" . }}
  labels:
    {{- include "k8s-google-oauth-broker.labels" . | nindent 4 }}
spec:
  replicas: {{ .Values.replicaCount }}
  strategy:
    type: {{ .Values.strategy }}
  selector:
    matchLabels:
      {{- include "k8s-google-oauth-broker.selectorLabels" . | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "k8s-google-oauth-broker.selectorLabels" . | nindent 8 }}
    spec:
      serviceAccountName: {{ include "k8s-google-oauth-broker.serviceAccountName" . }}
      automountServiceAccountToken: {{ .Values.serviceAccount.automountServiceAccountToken }}
      securityContext:
        {{- toYaml .Values.podSecurityContext | nindent 8 }}
      terminationGracePeriodSeconds: 30
      containers:
        - name: broker
          image: {{- if .Values.image.digest }} {{ printf "%s@%s" .Values.image.repository .Values.image.digest | quote }}{{- else }} {{ printf "%s:%s" .Values.image.repository .Values.image.tag | quote }}{{- end }}
          imagePullPolicy: {{ .Values.image.pullPolicy }}
          securityContext:
            {{- toYaml .Values.containerSecurityContext | nindent 12 }}
          ports:
            - name: internal
              containerPort: 8792
              protocol: TCP
            - name: callback
              containerPort: 8794
              protocol: TCP
          env:
            - name: POD_NAMESPACE
              valueFrom:
                fieldRef:
                  fieldPath: metadata.namespace
            - name: TOKEN_SECRET_NAME
              value: {{ .Values.tokenSecret.name | quote }}
            - name: BROKER_DEPLOYMENT_NAME
              value: {{ include "k8s-google-oauth-broker.fullname" . | quote }}
            - name: GOOGLE_OAUTH_CLIENT_ID_FILE
              value: /var/run/google-oauth/client-id
            - name: GOOGLE_OAUTH_CLIENT_SECRET_FILE
              value: /var/run/google-oauth/client-secret
            - name: GOOGLE_OAUTH_REDIRECT_URI
              value: {{ .Values.redirectURI | quote }}
            - name: GOOGLE_OAUTH_SCOPES
              value: {{ join " " .Values.scopes | quote }}
            - name: INTERNAL_ADDR
              value: ":8792"
            - name: CALLBACK_ADDR
              value: ":8794"
          volumeMounts:
            - name: client-credentials
              mountPath: /var/run/google-oauth
              readOnly: true
          livenessProbe:
            httpGet:
              path: /health
              port: internal
            periodSeconds: 10
            timeoutSeconds: 2
          readinessProbe:
            httpGet:
              path: /ready
              port: internal
            periodSeconds: 10
            timeoutSeconds: 2
          resources:
            {{- toYaml .Values.resources | nindent 12 }}
      volumes:
        - name: client-credentials
          secret:
            secretName: {{ include "k8s-google-oauth-broker.clientSecretName" . }}
            defaultMode: 0440
            items:
              - key: {{ if and (ne .Values.googleOAuth.clientId "") (ne .Values.googleOAuth.clientSecret "") }}"clientId"{{ else }}{{ .Values.googleOAuth.existingSecret.clientIdKey | quote }}{{ end }}
                path: client-id
              - key: {{ if and (ne .Values.googleOAuth.clientId "") (ne .Values.googleOAuth.clientSecret "") }}"clientSecret"{{ else }}{{ .Values.googleOAuth.existingSecret.clientSecretKey | quote }}{{ end }}
                path: client-secret
