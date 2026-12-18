{{/*
Chart name, overridable with nameOverride.
*/}}
{{- define "blitz-engine.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Fully qualified app name. A release name that already contains the chart name
is used as is, so release "blitz-engine" yields "blitz-engine".
The result is capped at 56 characters to leave room for the "-stable" suffix.
*/}}
{{- define "blitz-engine.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 56 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 56 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 56 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "blitz-engine.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Selector labels shared by every pod of the release, stable and canary alike.
The Service, PodDisruptionBudget, NetworkPolicy and ServiceMonitor select on them.
*/}}
{{- define "blitz-engine.selectorLabels" -}}
app: {{ include "blitz-engine.name" . }}
app.kubernetes.io/name: {{ include "blitz-engine.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "blitz-engine.labels" -}}
helm.sh/chart: {{ include "blitz-engine.chart" . }}
{{ include "blitz-engine.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Deployment for one release track. Call with:
  dict "root" $ "track" "stable"|"canary" "appVersion" <string> "replicas" <int or nil> "imageTag" <string>
A nil replicas omits spec.replicas so an HPA owns the count.
The selector adds the version label so the stable and canary ReplicaSets never overlap.
*/}}
{{- define "blitz-engine.deployment" -}}
{{- $root := .root -}}
{{- $v := $root.Values -}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "blitz-engine.fullname" $root }}-{{ .track }}
  labels:
    {{- include "blitz-engine.labels" $root | nindent 4 }}
    version: {{ .track }}
spec:
  {{- if not (kindIs "invalid" .replicas) }}
  replicas: {{ .replicas }}
  {{- end }}
  selector:
    matchLabels:
      {{- include "blitz-engine.selectorLabels" $root | nindent 6 }}
      version: {{ .track }}
  template:
    metadata:
      {{- with $v.podAnnotations }}
      annotations:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      labels:
        {{- include "blitz-engine.labels" $root | nindent 8 }}
        version: {{ .track }}
    spec:
      automountServiceAccountToken: false
      terminationGracePeriodSeconds: {{ $v.terminationGracePeriodSeconds }}
      securityContext:
        {{- toYaml $v.podSecurityContext | nindent 8 }}
      containers:
        - name: blitz-engine
          image: "{{ $v.image.repository }}:{{ .imageTag }}"
          imagePullPolicy: {{ $v.image.pullPolicy }}
          ports:
            - name: http
              containerPort: {{ $v.containerPort }}
              protocol: TCP
          env:
            - name: PORT
              value: {{ $v.containerPort | quote }}
            - name: APP_VERSION
              value: {{ .appVersion | quote }}
            - name: LOG_LEVEL
              value: {{ $v.logLevel | quote }}
            - name: SIM_WORKERS
              value: {{ $v.simWorkers | quote }}
          livenessProbe:
            httpGet:
              path: /healthz
              port: http
            periodSeconds: 10
            timeoutSeconds: 2
            failureThreshold: 3
          readinessProbe:
            httpGet:
              path: /readyz
              port: http
            periodSeconds: 5
            timeoutSeconds: 2
            failureThreshold: 1
          resources:
            {{- toYaml $v.resources | nindent 12 }}
          securityContext:
            {{- toYaml $v.securityContext | nindent 12 }}
      {{- with $v.nodeSelector }}
      nodeSelector:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with $v.affinity }}
      affinity:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with $v.tolerations }}
      tolerations:
        {{- toYaml . | nindent 8 }}
      {{- end }}
{{- end }}

{{/*
"true" when the HPA owns the stable track: autoscaling on and canary off.
Canary mode pins a fixed 9:1 replica split, so it always wins over autoscaling.
*/}}
{{- define "blitz-engine.hpaEnabled" -}}
{{- if and .Values.autoscaling.enabled (not .Values.canary.enabled) }}true{{ end }}
{{- end }}

{{/*
Stable replica count as YAML-friendly text; empty when the HPA owns it.
*/}}
{{- define "blitz-engine.stableReplicas" -}}
{{- if .Values.canary.enabled }}
{{- .Values.canary.stableReplicas }}
{{- else if not (include "blitz-engine.hpaEnabled" .) }}
{{- .Values.stable.replicas }}
{{- end }}
{{- end }}
