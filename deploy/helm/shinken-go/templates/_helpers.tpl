{{/*
Expand the name of the chart.
*/}}
{{- define "shinken-go.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "shinken-go.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "shinken-go.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "shinken-go.labels" -}}
helm.sh/chart: {{ include "shinken-go.chart" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: {{ include "shinken-go.name" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
{{- end }}

{{/*
Selector labels for a given component (expects dict "root" . "component" "<name>").
*/}}
{{- define "shinken-go.selectorLabels" -}}
app.kubernetes.io/name: {{ include "shinken-go.name" .root }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/*
Backend container image reference.
*/}}
{{- define "shinken-go.backendImage" -}}
{{- $tag := default .Chart.AppVersion .Values.images.backend.tag -}}
{{- printf "%s:%s" .Values.images.backend.repository $tag -}}
{{- end }}

{{/*
Web UI container image reference.
*/}}
{{- define "shinken-go.webImage" -}}
{{- $tag := default .Chart.AppVersion .Values.images.web.tag -}}
{{- printf "%s:%s" .Values.images.web.repository $tag -}}
{{- end }}

{{/*
Secret name holding cluster credentials.
*/}}
{{- define "shinken-go.secretName" -}}
{{- if .Values.security.existingSecret }}
{{- .Values.security.existingSecret }}
{{- else }}
{{- printf "%s-secrets" (include "shinken-go.fullname" .) }}
{{- end }}
{{- end }}

{{/*
Inter-daemon RPC URL scheme (http or https when mTLS is enabled).
*/}}
{{- define "shinken-go.rpcScheme" -}}
{{- if .Values.rpcTLS.enabled -}}https{{- else -}}http{{- end -}}
{{- end }}

{{/*
Common inter-daemon RPC auth & TLS environment variables.
*/}}
{{- define "shinken-go.rpcEnv" -}}
- name: SHINKEN_RPC_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ include "shinken-go.secretName" . }}
      key: rpc-token
{{- if .Values.rpcTLS.enabled }}
- name: SHINKEN_RPC_TLS_CERT
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.certFile | quote }}
- name: SHINKEN_RPC_TLS_KEY
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.keyFile | quote }}
- name: SHINKEN_RPC_TLS_CA
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.caFile | quote }}
{{- end }}
{{- end }}

{{/*
Optional RPC mTLS volume mount.
*/}}
{{- define "shinken-go.rpcTLSVolumeMount" -}}
{{- if .Values.rpcTLS.enabled -}}
- name: rpc-tls
  mountPath: {{ .Values.rpcTLS.mountPath | quote }}
  readOnly: true
{{- end }}
{{- end }}

{{/*
Optional RPC mTLS volume.
*/}}
{{- define "shinken-go.rpcTLSVolume" -}}
{{- if .Values.rpcTLS.enabled -}}
- name: rpc-tls
  secret:
    secretName: {{ .Values.rpcTLS.secretName | quote }}
    defaultMode: 0400
{{- end }}
{{- end }}
