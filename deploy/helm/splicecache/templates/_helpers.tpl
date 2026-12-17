{{/*
Names. Resource names are cut at 50 characters so that the longest suffix the
chart adds ("-diagnostics") still fits the 63 character limit.
*/}}
{{- define "splicecache.name" -}}
{{- .Values.nameOverride | default .Chart.Name | trunc 50 | trimSuffix "-" -}}
{{- end -}}

{{- define "splicecache.fullname" -}}
{{- $base := include "splicecache.name" . -}}
{{- $full := printf "%s-%s" .Release.Name $base -}}
{{- if .Values.fullnameOverride -}}
{{- $full = .Values.fullnameOverride -}}
{{- else if contains $base .Release.Name -}}
{{- $full = .Release.Name -}}
{{- end -}}
{{- $full | trunc 50 | trimSuffix "-" -}}
{{- end -}}

{{- define "splicecache.store.fullname" -}}
{{- printf "%s-store" (include "splicecache.fullname" .) -}}
{{- end -}}

{{- define "splicecache.diagnostics.fullname" -}}
{{- printf "%s-diagnostics" (include "splicecache.fullname" .) -}}
{{- end -}}

{{/*
Labels.

Selector labels hold the name and the instance only. They never change during
the life of a release, which keeps Deployment and StatefulSet selectors valid
across upgrades. The bundled store server and the test pod use a different name so
that the server's Services do not select them.
*/}}
{{- define "splicecache.selectorLabels" -}}
app.kubernetes.io/name: {{ include "splicecache.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "splicecache.store.selectorLabels" -}}
app.kubernetes.io/name: {{ include "splicecache.name" . }}-store
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "splicecache.test.selectorLabels" -}}
app.kubernetes.io/name: {{ include "splicecache.name" . }}-test
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "splicecache.sharedLabels" -}}
app.kubernetes.io/part-of: splicecache
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "splicecache.labels" -}}
{{ include "splicecache.selectorLabels" . }}
app.kubernetes.io/component: server
app.kubernetes.io/version: {{ include "splicecache.imageVersion" . | quote }}
{{ include "splicecache.sharedLabels" . }}
{{- end -}}

{{/*
Pod template labels leave out the chart version, so that upgrading to a new
chart version with otherwise unchanged values does not restart pods.
*/}}
{{- define "splicecache.podLabels" -}}
{{ include "splicecache.selectorLabels" . }}
app.kubernetes.io/component: server
app.kubernetes.io/version: {{ include "splicecache.imageVersion" . | quote }}
app.kubernetes.io/part-of: splicecache
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "splicecache.store.podLabels" -}}
{{ include "splicecache.store.selectorLabels" . }}
app.kubernetes.io/component: store
app.kubernetes.io/version: {{ .Values.store.image.tag | default "unset" | toString | replace ":" "_" | replace "+" "_" | trunc 63 | quote }}
app.kubernetes.io/part-of: splicecache
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "splicecache.store.labels" -}}
{{ include "splicecache.store.selectorLabels" . }}
app.kubernetes.io/component: store
app.kubernetes.io/version: {{ .Values.store.image.tag | default "unset" | toString | replace ":" "_" | replace "+" "_" | trunc 63 | quote }}
{{ include "splicecache.sharedLabels" . }}
{{- end -}}

{{- define "splicecache.test.labels" -}}
{{ include "splicecache.test.selectorLabels" . }}
app.kubernetes.io/component: test
app.kubernetes.io/version: {{ include "splicecache.imageVersion" . | quote }}
{{ include "splicecache.sharedLabels" . }}
{{- end -}}

{{/*
Image reference and the version label derived from it.
*/}}
{{- define "splicecache.imageVersion" -}}
{{- .Values.image.tag | default .Chart.AppVersion | toString | replace "+" "_" | trunc 63 -}}
{{- end -}}

{{- define "splicecache.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion | toString) -}}
{{- end -}}
{{- end -}}

{{- define "splicecache.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- .Values.serviceAccount.name | default (include "splicecache.fullname" .) -}}
{{- else -}}
{{- .Values.serviceAccount.name | default "default" -}}
{{- end -}}
{{- end -}}

{{/*
Fixed paths inside the server container.
*/}}
{{- define "splicecache.configDir" -}}/etc/splicecache{{- end -}}
{{- define "splicecache.secretDir" -}}/run/secrets/splicecache{{- end -}}
{{- define "splicecache.runtimeDir" -}}/run/splicecache{{- end -}}

{{/*
Secret sources. Each helper prints a non-empty string when the thing it names
is configured, so it can be used in "if".
*/}}
{{- define "splicecache.secrets.configured" -}}
{{- if or .Values.secrets.existingSecret .Values.secrets.create -}}true{{- end -}}
{{- end -}}

{{- define "splicecache.secrets.name" -}}
{{- .Values.secrets.existingSecret | default (printf "%s-secrets" (include "splicecache.fullname" .)) -}}
{{- end -}}

{{- define "splicecache.secrets.key.inferenceApiKey" -}}
{{- if .Values.secrets.keys.inferenceApiKey -}}
{{- .Values.secrets.keys.inferenceApiKey -}}
{{- else if and .Values.secrets.create .Values.secrets.inferenceApiKey -}}
inference-api-key
{{- end -}}
{{- end -}}

{{- define "splicecache.secrets.key.semanticApiKey" -}}
{{- if .Values.secrets.keys.semanticApiKey -}}
{{- .Values.secrets.keys.semanticApiKey -}}
{{- else if and .Values.secrets.create .Values.secrets.semanticApiKey -}}
semantic-api-key
{{- end -}}
{{- end -}}

{{- define "splicecache.secrets.key.adminToken" -}}
{{- if .Values.secrets.keys.adminToken -}}
{{- .Values.secrets.keys.adminToken -}}
{{- else if and .Values.secrets.create .Values.secrets.adminToken -}}
admin-token
{{- end -}}
{{- end -}}

{{- define "splicecache.externalStore.configured" -}}
{{- if .Values.externalStore.existingSecret -}}true{{- end -}}
{{- end -}}

{{- define "splicecache.store.configured" -}}
{{- if or .Values.store.enabled (include "splicecache.externalStore.configured" .) -}}true{{- end -}}
{{- end -}}

{{/* Secret and key that hold the connection URL of the store server. */}}
{{- define "splicecache.storeUrl.secretName" -}}
{{- if .Values.store.enabled -}}
{{- .Values.store.auth.existingSecret | default (include "splicecache.store.fullname" .) -}}
{{- else -}}
{{- .Values.externalStore.existingSecret -}}
{{- end -}}
{{- end -}}

{{- define "splicecache.storeUrl.secretKey" -}}
{{- if .Values.store.enabled -}}
{{- .Values.store.auth.urlKey -}}
{{- else -}}
{{- .Values.externalStore.urlKey -}}
{{- end -}}
{{- end -}}

{{- define "splicecache.store.authSecretName" -}}
{{- .Values.store.auth.existingSecret | default (include "splicecache.store.fullname" .) -}}
{{- end -}}

{{/*
The storage backend the server will use: the configured key, or the server's
default for the mode.
*/}}
{{- define "splicecache.storageBackend" -}}
{{- $storage := .Values.config.storage | default dict -}}
{{- if include "splicecache.store.configured" . -}}
remote
{{- else if $storage.backend -}}
{{- $storage.backend -}}
{{- else if eq .Values.config.mode "demo" -}}
memory
{{- else -}}
remote
{{- end -}}
{{- end -}}

{{/*
The effective server configuration: the "config" values with the keys the
chart owns filled in. Printed as the content of splicecache.yaml.
*/}}
{{- define "splicecache.config" -}}
{{- $cfg := deepCopy .Values.config -}}
{{- $dir := include "splicecache.secretDir" . -}}

{{- $server := $cfg.server | default dict -}}
{{- $_ := set $server "runtime_dir" (include "splicecache.runtimeDir" .) -}}
{{- $_ := set $cfg "server" $server -}}

{{- if include "splicecache.secrets.configured" . -}}
{{- $auth := $cfg.auth | default dict -}}
{{- $_ := set $auth "credentials_file" (printf "%s/credentials" $dir) -}}
{{- $_ := set $auth "scope_secret_file" (printf "%s/scope-secret" $dir) -}}
{{- $_ := set $cfg "auth" $auth -}}
{{- end -}}

{{- if include "splicecache.store.configured" . -}}
{{- $storage := $cfg.storage | default dict -}}
{{- $_ := set $storage "backend" "remote" -}}
{{- $_ := set $storage "url_file" (printf "%s/storage-url" $dir) -}}
{{- $_ := set $cfg "storage" $storage -}}
{{- end -}}

{{- if include "splicecache.secrets.key.inferenceApiKey" . -}}
{{- $inference := $cfg.inference | default dict -}}
{{- $_ := set $inference "api_key_file" (printf "%s/inference-api-key" $dir) -}}
{{- $_ := set $cfg "inference" $inference -}}
{{- end -}}

{{- if include "splicecache.secrets.key.semanticApiKey" . -}}
{{- $semantic := $cfg.semantic | default dict -}}
{{- $_ := set $semantic "api_key_file" (printf "%s/semantic-api-key" $dir) -}}
{{- $_ := set $cfg "semantic" $semantic -}}
{{- end -}}

{{- /* Sections without keys are left out. */ -}}
{{- range $section, $body := $cfg -}}
{{- if and (kindIs "map" $body) (empty $body) -}}
{{- $_ := unset $cfg $section -}}
{{- end -}}
{{- end -}}

{{- printf "version: %d\n" ($cfg.version | int) -}}
{{- printf "mode: %s\n" $cfg.mode -}}
{{- toYaml (omit $cfg "version" "mode") -}}
{{- end -}}

{{/*
Termination grace period: the configured value, or the server's own shutdown
grace plus a margin.
*/}}
{{- define "splicecache.terminationGracePeriodSeconds" -}}
{{- if kindIs "invalid" .Values.terminationGracePeriodSeconds -}}
{{- $server := .Values.config.server | default dict -}}
{{- $grace := 30 -}}
{{- if hasKey $server "graceful_shutdown_s" -}}
{{- $grace = $server.graceful_shutdown_s | int -}}
{{- end -}}
{{- add $grace 15 -}}
{{- else -}}
{{- .Values.terminationGracePeriodSeconds | int -}}
{{- end -}}
{{- end -}}

{{/*
Whether the monitoring.coreos.com/v1 resources can be rendered.
Call with (dict "root" $ "section" .Values.serviceMonitor).
*/}}
{{- define "splicecache.monitoring.render" -}}
{{- if and .section.enabled (or .section.force (.root.Capabilities.APIVersions.Has "monitoring.coreos.com/v1")) -}}true{{- end -}}
{{- end -}}

{{/* Label matchers used in the alert expressions. */}}
{{- define "splicecache.metricsSelector" -}}
{{- if .Values.prometheusRule.selector -}}
{{- .Values.prometheusRule.selector -}}
{{- else -}}
{{- printf "namespace=%q,job=%q" .Release.Namespace (include "splicecache.diagnostics.fullname" .) -}}
{{- end -}}
{{- end -}}

{{/*
Checks that cannot be expressed in values.schema.json. Rendering stops with
the first problem found.
*/}}
{{- define "splicecache.validate" -}}
{{- $cfg := .Values.config -}}
{{- $mode := $cfg.mode -}}
{{- $auth := $cfg.auth | default dict -}}
{{- $storage := $cfg.storage | default dict -}}
{{- $semantic := $cfg.semantic | default dict -}}
{{- $inference := $cfg.inference | default dict -}}
{{- $backend := include "splicecache.storageBackend" . -}}

{{- if and .Values.store.enabled (include "splicecache.externalStore.configured" .) -}}
{{- fail "splicecache: store.enabled and externalStore are both set. Use the bundled store server or an external one, not both." -}}
{{- end -}}
{{- if and (include "splicecache.store.configured" .) (eq ($storage.backend | default "remote") "memory") -}}
{{- fail "splicecache: config.storage.backend is \"memory\" but a store server is configured. Remove config.storage.backend, or remove store/externalStore." -}}
{{- end -}}

{{- if eq $backend "remote" -}}
{{- if not (or (include "splicecache.store.configured" .) $storage.url $storage.url_file) -}}
{{- fail (printf "splicecache: mode %q keeps results on a store server but none is configured. Set externalStore.existingSecret (a Secret holding the URL) or store.enabled=true." $mode) -}}
{{- end -}}
{{- else -}}
{{- if gt (.Values.replicaCount | int) 1 -}}
{{- fail (printf "splicecache: replicaCount=%d needs remote storage. With in-process storage (mode demo or storage.backend=memory) every pod keeps its own separate cache. Use mode standard or full with a store server, or set replicaCount=1." (.Values.replicaCount | int)) -}}
{{- end -}}
{{- if .Values.autoscaling.enabled -}}
{{- fail "splicecache: autoscaling.enabled needs remote storage. With in-process storage (mode demo or storage.backend=memory) every pod keeps its own separate cache. Use mode standard or full with a store server, or disable autoscaling." -}}
{{- end -}}
{{- end -}}

{{- if and .Values.secrets.create .Values.secrets.existingSecret -}}
{{- fail "splicecache: set secrets.existingSecret or secrets.create=true, not both." -}}
{{- end -}}
{{- if .Values.secrets.create -}}
{{- if not .Values.secrets.credentials -}}
{{- fail "splicecache: secrets.create=true needs secrets.credentials (the content of the credentials file made with \"splicecache-server token\")." -}}
{{- end -}}
{{- if lt (len (.Values.secrets.scopeSecret | toString | trim)) 32 -}}
{{- fail "splicecache: secrets.create=true needs secrets.scopeSecret with at least 32 characters." -}}
{{- end -}}
{{- end -}}
{{- if ne $mode "demo" -}}
{{- if not (or (include "splicecache.secrets.configured" .) (and $auth.credentials_file $auth.scope_secret_file)) -}}
{{- fail (printf "splicecache: mode %q requires authentication. Set secrets.existingSecret to a Secret holding the credentials file and the scope secret (see the chart README), or secrets.create=true with the content." $mode) -}}
{{- end -}}
{{- end -}}

{{- if .Values.store.enabled -}}
{{- if or (not .Values.store.image.repository) (not .Values.store.image.tag) -}}
{{- fail "splicecache: store.enabled needs store.image.repository and store.image.tag. The chart has no default image: set the image of a RESP2 key-value server that you have verified with SpliceCache. Its entrypoint must accept the path of a configuration file as its only argument." -}}
{{- end -}}
{{- if not .Values.store.auth.existingSecret -}}
{{- if not (regexMatch "^[A-Za-z0-9._~-]{16,}$" (.Values.store.auth.password | toString)) -}}
{{- fail "splicecache: store.enabled needs store.auth.existingSecret, or store.auth.password with at least 16 characters from A-Z a-z 0-9 . _ ~ -" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- if ne $mode "demo" -}}
{{- $semanticOn := true -}}
{{- if hasKey $semantic "enabled" -}}
{{- $semanticOn = $semantic.enabled -}}
{{- end -}}
{{- if and $semanticOn (ne ($semantic.embedder | default "http") "builtin") (not $semantic.embeddings_url) -}}
{{- fail (printf "splicecache: mode %q uses an embedding service. Set config.semantic.embeddings_url, or config.semantic.embedder=builtin, or config.semantic.enabled=false." $mode) -}}
{{- end -}}
{{- end -}}
{{- if eq $mode "full" -}}
{{- if or (not $inference.base_url) (not $inference.model) -}}
{{- fail "splicecache: mode \"full\" needs a model engine. Set config.inference.base_url and config.inference.model." -}}
{{- end -}}
{{- if eq ($inference.engine | default "vllm") "none" -}}
{{- fail "splicecache: mode \"full\" needs a model engine. Set config.inference.engine to vllm or openai." -}}
{{- end -}}
{{- if ne ($inference.prefix_cache | default "required") "required" -}}
{{- fail "splicecache: mode \"full\" requires config.inference.prefix_cache=required." -}}
{{- end -}}
{{- else -}}
{{- if and (ne ($inference.engine | default "none") "none") (or (not $inference.base_url) (not $inference.model)) -}}
{{- fail "splicecache: config.inference.engine is set. Also set config.inference.base_url and config.inference.model." -}}
{{- end -}}
{{- end -}}

{{- if .Values.autoscaling.enabled -}}
{{- if gt (.Values.autoscaling.minReplicas | int) (.Values.autoscaling.maxReplicas | int) -}}
{{- fail "splicecache: autoscaling.minReplicas must not be greater than autoscaling.maxReplicas." -}}
{{- end -}}
{{- end -}}
{{- if .Values.podDisruptionBudget.enabled -}}
{{- if and (kindIs "invalid" .Values.podDisruptionBudget.minAvailable) (kindIs "invalid" .Values.podDisruptionBudget.maxUnavailable) -}}
{{- fail "splicecache: podDisruptionBudget.enabled needs minAvailable or maxUnavailable." -}}
{{- end -}}
{{- end -}}
{{- $serverCfg := $cfg.server | default dict -}}
{{- if and $serverCfg.admin_tls (or (not $serverCfg.tls_cert_file) (not $serverCfg.tls_key_file)) -}}
{{- fail "splicecache: config.server.admin_tls needs config.server.tls_cert_file and config.server.tls_key_file (mount the certificate with extraVolumes)." -}}
{{- end -}}
{{- $respCfg := $cfg.resp | default dict -}}
{{- if and $respCfg.tls (or (not $serverCfg.tls_cert_file) (not $serverCfg.tls_key_file)) -}}
{{- fail "splicecache: config.resp.tls needs config.server.tls_cert_file and config.server.tls_key_file (mount the certificate with extraVolumes)." -}}
{{- end -}}
{{- if and .Values.ingress.enabled (empty .Values.ingress.hosts) -}}
{{- fail "splicecache: ingress.enabled needs at least one entry in ingress.hosts." -}}
{{- end -}}
{{- end -}}
