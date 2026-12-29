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
Comma-separated primary (+ spare when enabled) Arbiter RPC URLs.
*/}}
{{- define "shinken-go.arbiterURLs" -}}
{{- $fullname := include "shinken-go.fullname" . -}}
{{- $scheme := include "shinken-go.rpcScheme" . -}}
{{- $primary := printf "%s://%s-arbiter:%v" $scheme $fullname .Values.arbiter.primary.port -}}
{{- if .Values.arbiter.spare.enabled -}}
{{- printf "%s,%s://%s-arbiter-spare:%v" $primary $scheme $fullname .Values.arbiter.spare.port -}}
{{- else -}}
{{- $primary -}}
{{- end -}}
{{- end }}

{{/*
SHA-256 digest of rendered secret.yaml (empty when security.existingSecret is used).
Never exposes plaintext secret values in Pod annotations.
*/}}
{{- define "shinken-go.secretChecksum" -}}
{{- if not .Values.security.existingSecret -}}
{{- include (print .Template.BasePath "/secret.yaml") . | sha256sum -}}
{{- end -}}
{{- end }}

{{/*
URL-encoded bundled PostgreSQL DSN (RFC 3986 safe for spaces and reserved characters).
*/}}
{{- define "shinken-go.bundledDatabaseURL" -}}
{{- $user := replace "+" "%20" (urlquery .Values.postgresql.auth.username) -}}
{{- $pass := replace "+" "%20" (urlquery .Values.postgresql.auth.password) -}}
{{- $db := replace "+" "%20" (urlquery .Values.postgresql.auth.database) -}}
{{- printf "postgres://%s:%s@%s-postgres:%v/%s?sslmode=%s" $user $pass (include "shinken-go.fullname" .) .Values.postgresql.port $db .Values.postgresql.sslMode -}}
{{- end }}

{{/*
PostgreSQL connection environment variables (supports bundled PG, externalSecretRef, or externalUrl).
When bundled PG is used without security.existingSecret, SHINKEN_DATABASE_URL is read from the
URL-encoded `database-url` key inside the generated Secret (zero plaintext password in Pod specs).
When security.existingSecret is used, `postgres-password` is expanded via $(POSTGRES_PASSWORD):
ensure it contains only RFC 3986 unreserved characters (or percent-encode it), or prefer
postgresql.enabled=false with postgresql.externalSecretRef pointing to a pre-encoded database-url.
*/}}
{{- define "shinken-go.databaseEnv" -}}
{{- $fullname := include "shinken-go.fullname" . -}}
{{- $secretName := include "shinken-go.secretName" . -}}
{{- if .Values.postgresql.enabled }}
{{- if .Values.security.existingSecret }}
- name: POSTGRES_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: postgres-password
- name: SHINKEN_DATABASE_URL
  value: {{ printf "postgres://%s:$(POSTGRES_PASSWORD)@%s-postgres:%v/%s?sslmode=%s" (replace "+" "%20" (urlquery .Values.postgresql.auth.username)) $fullname .Values.postgresql.port (replace "+" "%20" (urlquery .Values.postgresql.auth.database)) .Values.postgresql.sslMode | quote }}
{{- else }}
- name: SHINKEN_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: database-url
{{- end }}
{{- else if and .Values.postgresql.externalSecretRef .Values.postgresql.externalSecretRef.name }}
- name: SHINKEN_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ .Values.postgresql.externalSecretRef.name | quote }}
      key: {{ default "database-url" .Values.postgresql.externalSecretRef.key | quote }}
{{- else if .Values.postgresql.externalUrl }}
- name: SHINKEN_DATABASE_URL
  value: {{ .Values.postgresql.externalUrl | quote }}
{{- end }}
{{- end }}

{{/*
Common inter-daemon RPC auth & TLS environment variables.
*/}}
{{- define "shinken-go.rpcEnv" -}}
{{- $secretName := include "shinken-go.secretName" . -}}
- name: SHINKEN_RPC_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-token
{{- if .Values.security.rpcRoleTokens }}
- name: SHINKEN_RPC_ROLE_TOKENS
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-role-tokens
{{- else if .Values.security.existingSecret }}
- name: SHINKEN_RPC_ROLE_TOKENS
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-role-tokens
      optional: true
{{- end }}
{{- if .Values.security.metricsToken }}
- name: SHINKEN_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: metrics-token
{{- else if .Values.security.existingSecret }}
- name: SHINKEN_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: metrics-token
      optional: true
{{- end }}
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

{{/*
Graceful preStop sleep hook for zero-downtime rolling termination.
*/}}
{{- define "shinken-go.preStopLifecycle" -}}
{{- $sleep := int (default 0 .Values.lifecycle.preStopSleepSeconds) -}}
{{- if gt $sleep 0 -}}
lifecycle:
  preStop:
    exec:
      command:
        - /bin/sh
        - -c
        - {{ printf "sleep %d" $sleep | quote }}
{{- end }}
{{- end }}

{{/*
Pod anti-affinity block (expects dict "root" . "matchKey" "<label-key>" "matchValue" "<label-val>").
*/}}
{{- define "shinken-go.podAntiAffinity" -}}
{{- $mode := default "soft" .root.Values.affinity.podAntiAffinity -}}
{{- if eq $mode "hard" }}
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels:
            app.kubernetes.io/name: {{ include "shinken-go.name" .root }}
            app.kubernetes.io/instance: {{ .root.Release.Name }}
            {{ .matchKey }}: {{ .matchValue }}
{{- else if eq $mode "soft" }}
affinity:
  podAntiAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm:
          topologyKey: kubernetes.io/hostname
          labelSelector:
            matchLabels:
              app.kubernetes.io/name: {{ include "shinken-go.name" .root }}
              app.kubernetes.io/instance: {{ .root.Release.Name }}
              {{ .matchKey }}: {{ .matchValue }}
{{- end }}
{{- end }}

{{/*
Detect whether any active secret is still using a change-me-* placeholder or is empty.
Returns comma-separated list of offending value paths (empty string when all secrets are overridden).
*/}}
{{- define "shinken-go.insecureSecretsList" -}}
{{- if not .Values.security.existingSecret -}}
{{- $bad := list -}}
{{- if or (not .Values.security.rpcToken) (hasPrefix "change-me-" .Values.security.rpcToken) -}}
  {{- $bad = append $bad "security.rpcToken" -}}
{{- end -}}
{{- if or (not .Values.security.jwtSecret) (hasPrefix "change-me-" .Values.security.jwtSecret) (lt (len .Values.security.jwtSecret) 32) -}}
  {{- $bad = append $bad "security.jwtSecret" -}}
{{- end -}}
{{- if or (not .Values.security.adminPassword) (hasPrefix "change-me-" .Values.security.adminPassword) -}}
  {{- $bad = append $bad "security.adminPassword" -}}
{{- end -}}
{{- if and .Values.postgresql.enabled (or (not .Values.postgresql.auth.password) (hasPrefix "change-me-" .Values.postgresql.auth.password)) -}}
  {{- $bad = append $bad "postgresql.auth.password" -}}
{{- end -}}
{{- if and .Values.receiver.nsca.enabled (gt (int .Values.receiver.nsca.encryption) 0) (or (not .Values.receiver.nsca.password) (hasPrefix "change-me-" .Values.receiver.nsca.password)) -}}
  {{- $bad = append $bad "receiver.nsca.password" -}}
{{- end -}}
{{- if and .Values.security.protectMetrics (or (not .Values.security.metricsToken) (hasPrefix "change-me-" .Values.security.metricsToken)) -}}
  {{- $bad = append $bad "security.metricsToken" -}}
{{- end -}}
{{- if and .Values.oidc.enabled (or (not .Values.oidc.clientSecret) (hasPrefix "change-me-" .Values.oidc.clientSecret)) -}}
  {{- $bad = append $bad "oidc.clientSecret" -}}
{{- end -}}
{{- join ", " $bad -}}
{{- end -}}
{{- end }}

{{/*
Fail rendering when security.strictSecrets is true and insecure default credentials remain.
*/}}
{{- define "shinken-go.validateSecrets" -}}
{{- $bad := include "shinken-go.insecureSecretsList" . -}}
{{- $missingCfg := list -}}
{{- if .Values.oidc.enabled -}}
  {{- if not .Values.oidc.issuerURL -}}
    {{- $missingCfg = append $missingCfg "oidc.issuerURL" -}}
  {{- end -}}
  {{- if not .Values.oidc.clientID -}}
    {{- $missingCfg = append $missingCfg "oidc.clientID" -}}
  {{- end -}}
  {{- if not .Values.oidc.redirectURL -}}
    {{- $missingCfg = append $missingCfg "oidc.redirectURL" -}}
  {{- end -}}
{{- end -}}
{{- if and (not .Values.postgresql.enabled) (not (and .Values.postgresql.externalSecretRef .Values.postgresql.externalSecretRef.name)) (not .Values.postgresql.externalUrl) -}}
  {{- $missingCfg = append $missingCfg "postgresql.externalSecretRef.name or postgresql.externalUrl" -}}
{{- end -}}
{{- if and .Values.networkPolicy.enabled .Values.serviceMonitor.enabled .Values.serviceMonitor.daemons.enabled (not .Values.networkPolicy.prometheusNamespaceSelector) -}}
  {{- $missingCfg = append $missingCfg "networkPolicy.prometheusNamespaceSelector" -}}
{{- end -}}
{{- if and .Values.rpcTLS.enabled .Values.serviceMonitor.enabled .Values.serviceMonitor.daemons.enabled (not .Values.serviceMonitor.daemons.tlsConfig) -}}
  {{- $missingCfg = append $missingCfg "serviceMonitor.daemons.tlsConfig" -}}
{{- end -}}
{{- $issues := list -}}
{{- if $bad -}}
  {{- $issues = append $issues $bad -}}
{{- end -}}
{{- if $missingCfg -}}
  {{- $issues = append $issues (join ", " $missingCfg) -}}
{{- end -}}
{{- if and .Values.security.strictSecrets (gt (len $issues) 0) -}}
{{- fail (printf "Refusing to render with insecure/missing required settings (%s). Provide strong credentials (>=32 bytes for jwtSecret), required OIDC/DB settings, or set security.existingSecret." (join ", " $issues)) -}}
{{- end -}}
{{- end }}

{{/*
Schedulers refuse to start without the database, which prevents alerts from being sent twice.
*/}}
{{- define "shinken-go.validateDatabase" -}}
{{- $old := .Values.scheduler.database | default dict -}}
{{- if and (hasKey $old "enabled") (eq (toString $old.enabled) "false") -}}
{{- fail "scheduler.database.enabled=false is no longer possible: Schedulers need the database so that no alert is sent twice. Remove this setting." -}}
{{- end -}}
{{- if not (include "shinken-go.databaseEnv" .) -}}
{{- fail "No database is configured, and Schedulers need one. Set postgresql.enabled=true, postgresql.externalSecretRef.name or postgresql.externalUrl." -}}
{{- end -}}
{{- end }}

{{/*
Return "true" when migrateJob.enabled is unset or true, and "" when explicitly false.
Avoids Sprig `default true` treating boolean false as falsy.
*/}}
{{- define "shinken-go.migrateJobEnabled" -}}
{{- $mj := .Values.migrateJob | default dict -}}
{{- if hasKey $mj "enabled" -}}
  {{- if ne (toString $mj.enabled) "false" -}}true{{- end -}}
{{- else -}}true{{- end -}}
{{- end }}

{{/*
Shared seed-config initContainer script for primary and spare Arbiter pods.
*/}}
{{- define "shinken-go.arbiterSeedConfigScript" -}}
for f in /etc/shinken/config-cm/*; do
  [ -e "$f" ] || continue
  base="$(basename "$f")"
  [ "$base" = "satellites.cfg" ] && continue
  dst="/etc/shinken/config/$base"
{{- if .Values.arbiter.readOnlyConfig }}
  tmp="/etc/shinken/config/.${base}.tmp.$(hostname).$$"
  cp -L "$f" "$tmp" && mv -f "$tmp" "$dst"
{{- else }}
  if [ ! -e "$dst" ]; then
    tmp="/etc/shinken/config/.${base}.tmp.$(hostname).$$"
    cp -L "$f" "$tmp" && mv -f "$tmp" "$dst"
  fi
{{- end }}
done
mkdir -p /etc/shinken/config/packs
{{- end }}

{{/*
Enforce single-replica invariant for active/spare Arbiter and Scheduler Deployments,
and prevent Multi-Attach deadlocks when sharing a ReadWriteOnce PVC with arbiter spare.
*/}}
{{- define "shinken-go.validateReplicas" -}}
{{- if gt (int .Values.arbiter.primary.replicas) 1 -}}
{{- fail (printf "arbiter.primary.replicas must be <= 1 (got %v); use arbiter.spare.enabled=true for HA failover." .Values.arbiter.primary.replicas) -}}
{{- end -}}
{{- if and .Values.arbiter.spare.enabled (gt (int .Values.arbiter.spare.replicas) 1) -}}
{{- fail (printf "arbiter.spare.replicas must be <= 1 (got %v)." .Values.arbiter.spare.replicas) -}}
{{- end -}}
{{- if and (not .Values.arbiter.readOnlyConfig) .Values.arbiter.persistence.enabled (has "ReadWriteOnce" .Values.arbiter.persistence.accessModes) .Values.arbiter.spare.enabled -}}
{{- fail "arbiter.spare.enabled=true cannot share a ReadWriteOnce PVC when arbiter.readOnlyConfig=false (Multi-Attach deadlock). Use ReadWriteMany accessModes, set arbiter.readOnlyConfig=true, or disable arbiter.spare.enabled." -}}
{{- end -}}
{{- if gt (int .Values.scheduler.primary.replicas) 1 -}}
{{- fail (printf "scheduler.primary.replicas must be <= 1 (got %v); use scheduler.spare.enabled=true for HA failover." .Values.scheduler.primary.replicas) -}}
{{- end -}}
{{- if and .Values.scheduler.spare.enabled (gt (int .Values.scheduler.spare.replicas) 1) -}}
{{- fail (printf "scheduler.spare.replicas must be <= 1 (got %v)." .Values.scheduler.spare.replicas) -}}
{{- end -}}
{{- end }}
