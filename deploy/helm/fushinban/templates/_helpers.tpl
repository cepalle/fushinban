{{/*
Expand the name of the chart.
*/}}
{{- define "fushinban.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "fushinban.fullname" -}}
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
{{- define "fushinban.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "fushinban.labels" -}}
helm.sh/chart: {{ include "fushinban.chart" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: {{ include "fushinban.name" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
{{- end }}

{{/*
Selector labels for a given component (expects dict "root" . "component" "<name>").
*/}}
{{- define "fushinban.selectorLabels" -}}
app.kubernetes.io/name: {{ include "fushinban.name" .root }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/*
Backend container image reference.
*/}}
{{- define "fushinban.backendImage" -}}
{{- $tag := default .Chart.AppVersion .Values.images.backend.tag -}}
{{- printf "%s:%s" .Values.images.backend.repository $tag -}}
{{- end }}

{{/*
Web UI container image reference.
*/}}
{{- define "fushinban.webImage" -}}
{{- $tag := default .Chart.AppVersion .Values.images.web.tag -}}
{{- printf "%s:%s" .Values.images.web.repository $tag -}}
{{- end }}

{{/*
ServiceAccount name for Fushinban workloads (empty when create=false and name=""
so the default ServiceAccount is used without emitting an empty field).
*/}}
{{- define "fushinban.serviceAccountName" -}}
{{- $sa := .Values.serviceAccount | default dict -}}
{{- if $sa.create -}}
{{- default (include "fushinban.fullname" .) $sa.name -}}
{{- else -}}
{{- default "" $sa.name -}}
{{- end -}}
{{- end }}

{{/*
Pod spec ServiceAccount settings. Always sets automountServiceAccountToken
(defaulting strictly to false for zero-RBAC least privilege), and renders
serviceAccountName when serviceAccount.create is true or serviceAccount.name is set.
*/}}
{{- define "fushinban.podServiceAccount" -}}
{{- $sa := .Values.serviceAccount | default dict -}}
{{- $saName := include "fushinban.serviceAccountName" . -}}
{{- if $saName -}}
serviceAccountName: {{ $saName }}
{{ end -}}
automountServiceAccountToken: {{ if and (hasKey $sa "automountServiceAccountToken") (eq (toString $sa.automountServiceAccountToken) "true") }}true{{ else }}false{{ end }}
{{- end }}

{{/*
Secret name holding cluster credentials.
*/}}
{{- define "fushinban.secretName" -}}
{{- if .Values.security.existingSecret }}
{{- .Values.security.existingSecret }}
{{- else }}
{{- printf "%s-secrets" (include "fushinban.fullname" .) }}
{{- end }}
{{- end }}

{{/*
Inter-daemon RPC URL scheme (http or https when mTLS is enabled).
*/}}
{{- define "fushinban.rpcScheme" -}}
{{- if .Values.rpcTLS.enabled -}}https{{- else -}}http{{- end -}}
{{- end }}

{{/*
Kubernetes httpGet probe scheme for inter-daemon RPC ports (HTTP or HTTPS).
*/}}
{{- define "fushinban.rpcProbeScheme" -}}
{{- if .Values.rpcTLS.enabled -}}HTTPS{{- else -}}HTTP{{- end -}}
{{- end }}

{{/*
Standard HTTP /healthz (startup/liveness) and /readyz (readiness) probes on daemon RPC port.
*/}}
{{- define "fushinban.rpcProbes" -}}
{{- $scheme := include "fushinban.rpcProbeScheme" . -}}
startupProbe:
  httpGet:
    path: /healthz
    port: rpc
    scheme: {{ $scheme }}
  periodSeconds: 2
  failureThreshold: 30
livenessProbe:
  httpGet:
    path: /healthz
    port: rpc
    scheme: {{ $scheme }}
  initialDelaySeconds: 5
  periodSeconds: 10
readinessProbe:
  httpGet:
    path: /readyz
    port: rpc
    scheme: {{ $scheme }}
  initialDelaySeconds: 3
  periodSeconds: 5
{{- end }}

{{/*
Lightweight wait-and-migrate initContainer for bundled PostgreSQL fresh installs when
migrateJob.enabled is true (prevents `helm install --wait` deadlocks while keeping
FUSHINBAN_AUTO_MIGRATE="false" on runtime Brokers; `fushinban migrate` is advisory-locked
and idempotent across concurrent pod starts).
*/}}
{{- define "fushinban.waitAndMigrateInitContainer" -}}
- name: wait-and-migrate
  image: {{ include "fushinban.backendImage" . | quote }}
  imagePullPolicy: {{ .Values.images.backend.pullPolicy }}
  securityContext:
    {{- toYaml .Values.containerSecurityContext | nindent 4 }}
  command:
    - /bin/sh
    - -ec
    - |
      i=0
      until /app/fushinban migrate; do
        i=$((i + 1))
        if [ "$i" -ge 60 ]; then
          echo "wait-and-migrate: exceeded retry limit waiting for PostgreSQL" >&2
          exit 1
        fi
        sleep 2
      done
  env:
    {{- include "fushinban.databaseEnv" . | nindent 4 }}
    {{- include "fushinban.runtimeEnv" . | nindent 4 }}
  volumeMounts:
    - name: tmp
      mountPath: /tmp
  resources:
    {{- toYaml .Values.migrateJob.resources | nindent 4 }}
{{- end }}

{{/*
Comma-separated primary (+ spare when enabled) Arbiter RPC URLs.
*/}}
{{- define "fushinban.arbiterURLs" -}}
{{- $fullname := include "fushinban.fullname" . -}}
{{- $scheme := include "fushinban.rpcScheme" . -}}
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
{{- define "fushinban.secretChecksum" -}}
{{- if not .Values.security.existingSecret -}}
{{- include (print .Template.BasePath "/secret.yaml") . | sha256sum -}}
{{- end -}}
{{- end }}

{{/*
URL-encoded bundled PostgreSQL DSN (RFC 3986 safe for spaces and reserved characters).
*/}}
{{- define "fushinban.bundledDatabaseURL" -}}
{{- $user := replace "+" "%20" (urlquery .Values.postgresql.auth.username) -}}
{{- $pass := replace "+" "%20" (urlquery .Values.postgresql.auth.password) -}}
{{- $db := replace "+" "%20" (urlquery .Values.postgresql.auth.database) -}}
{{- printf "postgres://%s:%s@%s-postgres:%v/%s?sslmode=%s" $user $pass (include "fushinban.fullname" .) .Values.postgresql.port $db .Values.postgresql.sslMode -}}
{{- end }}

{{/*
PostgreSQL connection environment variables (supports bundled PG, externalSecretRef, or externalUrl).
When bundled PG is used without security.existingSecret, FUSHINBAN_DATABASE_URL is read from the
URL-encoded `database-url` key inside the generated Secret (zero plaintext password in Pod specs).
When security.existingSecret is used, `postgres-password` is expanded via $(POSTGRES_PASSWORD):
ensure it contains only RFC 3986 unreserved characters (or percent-encode it), or prefer
postgresql.enabled=false with postgresql.externalSecretRef pointing to a pre-encoded database-url.
*/}}
{{- define "fushinban.databaseEnv" -}}
{{- $fullname := include "fushinban.fullname" . -}}
{{- $secretName := include "fushinban.secretName" . -}}
{{- if .Values.postgresql.enabled }}
{{- if .Values.security.existingSecret }}
- name: POSTGRES_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: postgres-password
- name: FUSHINBAN_DATABASE_URL
  value: {{ printf "postgres://%s:$(POSTGRES_PASSWORD)@%s-postgres:%v/%s?sslmode=%s" (replace "+" "%20" (urlquery .Values.postgresql.auth.username)) $fullname .Values.postgresql.port (replace "+" "%20" (urlquery .Values.postgresql.auth.database)) .Values.postgresql.sslMode | quote }}
{{- else }}
- name: FUSHINBAN_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: database-url
{{- end }}
{{- else if and .Values.postgresql.externalSecretRef .Values.postgresql.externalSecretRef.name }}
- name: FUSHINBAN_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ .Values.postgresql.externalSecretRef.name | quote }}
      key: {{ default "database-url" .Values.postgresql.externalSecretRef.key | quote }}
{{- else if .Values.postgresql.externalUrl }}
- name: FUSHINBAN_DATABASE_URL
  value: {{ .Values.postgresql.externalUrl | quote }}
{{- end }}
{{- end }}

{{/*
Go runtime memory/GC tuning environment variables (cgroup-aware GOMEMLIMIT auto-detection
plus optional explicit GOMEMLIMIT / GOGC overrides).
*/}}
{{- define "fushinban.runtimeEnv" -}}
{{- $rt := .Values.runtime | default dict -}}
{{- $auto := true -}}
{{- if and (hasKey $rt "autoMemLimit") (not (kindIs "invalid" $rt.autoMemLimit)) -}}
  {{- $auto = $rt.autoMemLimit -}}
{{- end -}}
- name: FUSHINBAN_AUTO_MEMLIMIT
  value: {{ $auto | quote }}
{{- if and (hasKey $rt "memLimitRatio") (not (kindIs "invalid" $rt.memLimitRatio)) (ne (toString $rt.memLimitRatio) "") }}
- name: FUSHINBAN_MEMLIMIT_RATIO
  value: {{ $rt.memLimitRatio | quote }}
{{- end }}
{{- if and (hasKey $rt "gomemlimit") (not (kindIs "invalid" $rt.gomemlimit)) (ne (toString $rt.gomemlimit) "") }}
- name: GOMEMLIMIT
  value: {{ $rt.gomemlimit | quote }}
{{- end }}
{{- if and (hasKey $rt "gogc") (not (kindIs "invalid" $rt.gogc)) (ne (toString $rt.gogc) "") }}
- name: GOGC
  value: {{ $rt.gogc | quote }}
{{- end }}
{{- end }}

{{/*
Common inter-daemon RPC auth & TLS environment variables.
*/}}
{{- define "fushinban.rpcEnv" -}}
{{- $secretName := include "fushinban.secretName" . -}}
- name: FUSHINBAN_RPC_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-token
{{- if .Values.security.rpcRoleTokens }}
- name: FUSHINBAN_RPC_ROLE_TOKENS
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-role-tokens
{{- else if .Values.security.existingSecret }}
- name: FUSHINBAN_RPC_ROLE_TOKENS
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: rpc-role-tokens
      optional: true
{{- end }}
{{- if .Values.security.metricsToken }}
- name: FUSHINBAN_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: metrics-token
{{- else if .Values.security.existingSecret }}
- name: FUSHINBAN_METRICS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ $secretName }}
      key: metrics-token
      optional: true
{{- end }}
{{- if .Values.rpcTLS.enabled }}
- name: FUSHINBAN_RPC_TLS_CERT
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.certFile | quote }}
- name: FUSHINBAN_RPC_TLS_KEY
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.keyFile | quote }}
- name: FUSHINBAN_RPC_TLS_CA
  value: {{ printf "%s/%s" .Values.rpcTLS.mountPath .Values.rpcTLS.caFile | quote }}
{{- end }}
{{- end }}

{{/*
Optional RPC mTLS volume mount.
*/}}
{{- define "fushinban.rpcTLSVolumeMount" -}}
{{- if .Values.rpcTLS.enabled -}}
- name: rpc-tls
  mountPath: {{ .Values.rpcTLS.mountPath | quote }}
  readOnly: true
{{- end }}
{{- end }}

{{/*
Optional RPC mTLS volume.
*/}}
{{- define "fushinban.rpcTLSVolume" -}}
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
{{- define "fushinban.preStopLifecycle" -}}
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
{{- define "fushinban.podAntiAffinity" -}}
{{- $mode := default "soft" .root.Values.affinity.podAntiAffinity -}}
{{- if eq $mode "hard" }}
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels:
            app.kubernetes.io/name: {{ include "fushinban.name" .root }}
            app.kubernetes.io/instance: {{ .root.Release.Name }}
            {{ .matchKey }}: {{ .matchValue }}
          {{- with .exceptComponent }}
          matchExpressions:
            - { key: app.kubernetes.io/component, operator: NotIn, values: [{{ . }}] }
          {{- end }}
{{- else if eq $mode "soft" }}
affinity:
  podAntiAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm:
          topologyKey: kubernetes.io/hostname
          labelSelector:
            matchLabels:
              app.kubernetes.io/name: {{ include "fushinban.name" .root }}
              app.kubernetes.io/instance: {{ .root.Release.Name }}
              {{ .matchKey }}: {{ .matchValue }}
            {{- with .exceptComponent }}
            matchExpressions:
              - { key: app.kubernetes.io/component, operator: NotIn, values: [{{ . }}] }
            {{- end }}
{{- end }}
{{- end }}

{{/*
Detect whether any active secret is still using a change-me-* placeholder or is empty.
Returns comma-separated list of offending value paths (empty string when all secrets are overridden).
*/}}
{{- define "fushinban.insecureSecretsList" -}}
{{- if not .Values.security.existingSecret -}}
{{- $bad := list -}}
{{- if or (not .Values.security.rpcToken) (hasPrefix "change-me-" .Values.security.rpcToken) -}}
  {{- $bad = append $bad "security.rpcToken" -}}
{{- end -}}
{{- if and .Values.security.rpcRoleTokens (contains "change-me-" .Values.security.rpcRoleTokens) -}}
  {{- $bad = append $bad "security.rpcRoleTokens" -}}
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
{{- define "fushinban.validateSecrets" -}}
{{- $bad := include "fushinban.insecureSecretsList" . -}}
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
{{- if and .Values.ingress.enabled (not (trim (default "" .Values.security.trustedProxies))) -}}
  {{- $missingCfg = append $missingCfg "security.trustedProxies" -}}
{{- end -}}
{{- if and .Values.receiver.nsca.enabled (not (and .Values.receiver.nsca.tls.enabled .Values.receiver.nsca.tls.secretName)) -}}
  {{- $missingCfg = append $missingCfg "receiver.nsca.tls.enabled+secretName (non-loopback NSCA requires TLS under strictSecrets)" -}}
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
Schedulers and HA/ephemeral-writable Arbiters require the database.
*/}}
{{- define "fushinban.validateDatabase" -}}
{{- $old := .Values.scheduler.database | default dict -}}
{{- if and (hasKey $old "enabled") (eq (toString $old.enabled) "false") -}}
{{- fail "scheduler.database.enabled=false is no longer possible: Schedulers need the database so that no alert is sent twice. Remove this setting." -}}
{{- end -}}
{{- if not (include "fushinban.databaseEnv" .) -}}
{{- fail "No database is configured, and Schedulers need one. Set postgresql.enabled=true, postgresql.externalSecretRef.name or postgresql.externalUrl." -}}
{{- end -}}
{{- if and (not .Values.arbiter.database.enabled) .Values.arbiter.spare.enabled -}}
{{- fail "arbiter.database.enabled=false is forbidden when arbiter.spare.enabled=true: Arbiter HA leader election (PostgreSQL LeaseStore) and canonical config sync require a database. Set arbiter.database.enabled=true or disable arbiter.spare.enabled." -}}
{{- end -}}
{{- if and (not .Values.arbiter.database.enabled) (not .Values.arbiter.readOnlyConfig) (not .Values.arbiter.persistence.enabled) -}}
{{- fail "arbiter.database.enabled=false is forbidden when arbiter.readOnlyConfig=false and arbiter.persistence.enabled=false: live config edits on an emptyDir volume would be lost on pod restart. Enable arbiter.database.enabled=true, arbiter.persistence.enabled=true, or set arbiter.readOnlyConfig=true." -}}
{{- end -}}
{{- end }}

{{/*
Return "true" when migrateJob.enabled is unset or true, and "" when explicitly false.
Avoids Sprig `default true` treating boolean false as falsy.
*/}}
{{- define "fushinban.migrateJobEnabled" -}}
{{- $mj := .Values.migrateJob | default dict -}}
{{- if hasKey $mj "enabled" -}}
  {{- if ne (toString $mj.enabled) "false" -}}true{{- end -}}
{{- else -}}true{{- end -}}
{{- end }}

{{/*
Shared seed-config initContainer script for primary and spare Arbiter pods.
*/}}
{{- define "fushinban.arbiterSeedConfigScript" -}}
for f in /etc/fushinban/config-cm/*; do
  [ -e "$f" ] || continue
  base="$(basename "$f")"
  [ "$base" = "satellites.cfg" ] && continue
  dst="/etc/fushinban/config/$base"
{{- if .Values.arbiter.readOnlyConfig }}
  tmp="/etc/fushinban/config/.${base}.tmp.$(hostname).$$"
  cp -L "$f" "$tmp" && mv -f "$tmp" "$dst"
{{- else }}
  if [ ! -e "$dst" ]; then
    tmp="/etc/fushinban/config/.${base}.tmp.$(hostname).$$"
    cp -L "$f" "$tmp" && mv -f "$tmp" "$dst"
  fi
{{- end }}
done
mkdir -p /etc/fushinban/config/packs
{{- end }}

{{/*
The Schedulers, as a YAML list: scheduler.primary.replicas active ones, each with its own name and
address, then the spare. The first one keeps the names it had when there could be only one.
*/}}
{{- define "fushinban.schedulers" -}}
{{- $primary := .Values.scheduler.primary -}}
{{- $list := list -}}
{{- range $i := until (max 1 (int $primary.replicas) | int) -}}
{{- $component := ternary "scheduler" (printf "scheduler-%d" (add1 $i)) (eq $i 0) -}}
{{- $list = append $list (dict "name" (printf "scheduler-%d" (add1 $i)) "component" $component "container" "scheduler" "replicas" (min 1 (int $primary.replicas)) "spare" false "values" $primary) -}}
{{- end -}}
{{- if .Values.scheduler.spare.enabled -}}
{{- $spare := .Values.scheduler.spare -}}
{{- $list = append $list (dict "name" "scheduler-spare" "component" "scheduler-spare" "container" "scheduler-spare" "replicas" $spare.replicas "spare" true "values" $spare) -}}
{{- end -}}
{{- toYaml $list -}}
{{- end }}

{{/*
Enforce single-replica invariant for active/spare Arbiter and spare Scheduler Deployments,
and ensure primary and spare Arbiters never share the same PVC claim.
*/}}
{{- define "fushinban.validateReplicas" -}}
{{- if gt (int .Values.arbiter.primary.replicas) 1 -}}
{{- fail (printf "arbiter.primary.replicas must be <= 1 (got %v); use arbiter.spare.enabled=true for HA failover." .Values.arbiter.primary.replicas) -}}
{{- end -}}
{{- if and .Values.arbiter.spare.enabled (gt (int .Values.arbiter.spare.replicas) 1) -}}
{{- fail (printf "arbiter.spare.replicas must be <= 1 (got %v)." .Values.arbiter.spare.replicas) -}}
{{- end -}}
{{- if and (not .Values.arbiter.readOnlyConfig) .Values.arbiter.persistence.enabled .Values.arbiter.spare.enabled .Values.arbiter.persistence.existingClaim -}}
  {{- if or (not .Values.arbiter.persistence.spareExistingClaim) (eq .Values.arbiter.persistence.spareExistingClaim .Values.arbiter.persistence.existingClaim) -}}
  {{- fail "arbiter.persistence.spareExistingClaim must be set to a distinct PVC claim from arbiter.persistence.existingClaim when arbiter.spare.enabled=true (Arbiters must not share a PVC; PostgreSQL canonical config sync handles HA replication)." -}}
  {{- end -}}
{{- end -}}
{{- if and .Values.scheduler.spare.enabled (gt (int .Values.scheduler.spare.replicas) 1) -}}
{{- fail (printf "scheduler.spare.replicas must be <= 1 (got %v)." .Values.scheduler.spare.replicas) -}}
{{- end -}}
{{- end }}
