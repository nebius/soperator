{{/*
Expand the name of the chart.
*/}}
{{- define "soperator-activechecks.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "soperator-activechecks.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}
{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "soperator-activechecks.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "soperator-activechecks.labels" -}}
helm.sh/chart: {{ include "soperator-activechecks.chart" . }}
{{ include "soperator-activechecks.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "soperator-activechecks.selectorLabels" -}}
app.kubernetes.io/name: {{ include "soperator-activechecks.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "soperator-activechecks.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "soperator-activechecks.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* Resolve a default image for the selected Slurm version. */}}
{{- define "soperator-activechecks.slurmImageTag" -}}
{{- $version := required "slurmVersion must be provided" .Values.slurmVersion -}}
{{- required (printf "imageTagsBySlurmVersion must contain Slurm %s" $version) (index .Values.imageTagsBySlurmVersion $version) -}}
{{- end -}}

{{- define "soperator-activechecks.slurmImage" -}}
{{- if .override -}}
{{- .override -}}
{{- else -}}
{{- printf "%s/%s:%s" .root.Values.images.repository .name (include "soperator-activechecks.slurmImageTag" .root) -}}
{{- end -}}
{{- end -}}

{{/*
Resolve NCCL tests version from cudaVersion.
If .Values.ncclTestsVersion is non-empty, use it (flat override).
Otherwise, look up from .Values.ncclTestsVersions map.
*/}}
{{- define "soperator-activechecks.ncclTestsVersion" -}}
{{- if .Values.ncclTestsVersion -}}
  {{- .Values.ncclTestsVersion -}}
{{- else -}}
  {{- required (printf "ncclTestsVersions must contain an entry for CUDA %s, or set ncclTestsVersion explicitly" .Values.cudaVersion) (index .Values.ncclTestsVersions (printf "%v" .Values.cudaVersion)) -}}
{{- end -}}
{{- end -}}

{{/*
Render script content from a file with optional tpl evaluation.
*/}}
{{- define "soperator-activechecks.renderScript" -}}
{{- $content := .ctx.Files.Get .path -}}
{{- tpl $content .ctx -}}
{{- end -}}

{{/*
Render munge container with defaults that match the existing checks.
*/}}
{{- define "soperator-activechecks.renderMungeContainer" -}}
{{- $ctx := default .ctx .renderCtx -}}
{{- $raw := default dict .container -}}
{{- $container := fromYaml (tpl (toYaml $raw) $ctx) -}}
{{- $defaultImage := include "soperator-activechecks.slurmImage" (dict "root" $ctx "name" "munge" "override" $ctx.Values.images.munge) -}}
{{- $image := default $defaultImage $container.image -}}
{{- $appArmor := default "unconfined" $container.appArmorProfile -}}
appArmorProfile: {{ $appArmor }}
image: {{ tpl $image $ctx | quote }}
{{- end -}}

{{/*
Render slurmJobSpec for an ActiveCheck.
*/}}
{{- define "soperator-activechecks.slurmJobSpec" -}}
{{- $ctx := .ctx -}}
{{- $spec := default dict .check.slurmJobSpec -}}
{{- $jobContainerRaw := default dict $spec.jobContainer -}}
{{- $slurmJobImage := include "soperator-activechecks.slurmImage" (dict "root" $ctx "name" "slurm_check_job" "override" $ctx.Values.images.slurmJob) -}}
{{- $baseContainer := dict "appArmorProfile" "unconfined" "image" $slurmJobImage -}}
{{- $_ := set $baseContainer "env" $ctx.Values.jobContainer.env -}}
{{- $_ := set $baseContainer "volumeMounts" $ctx.Values.jobContainer.volumeMounts -}}
{{- $_ := set $baseContainer "volumes" $ctx.Values.jobContainer.volumes -}}
{{- $_ := set $baseContainer "imagePullPolicy" $ctx.Values.jobContainer.imagePullPolicy -}}
{{- $_ := set $baseContainer "imagePullSecrets" $ctx.Values.jobContainer.imagePullSecrets -}}
{{- $jobContainer := mustMerge (omit $jobContainerRaw "extraEnv" "extraVolumeMounts" "extraVolumes") $baseContainer -}}
{{- $env := default (list) $jobContainer.env -}}
{{- $workingDir := default "" $jobContainer.workingDir -}}
{{- with $jobContainerRaw.extraEnv }}{{- $env = concat $env (fromYamlArray (tpl (toYaml .) $ctx)) -}}{{- end }}
{{- $volumeMounts := default (list) $jobContainer.volumeMounts -}}
{{- with $jobContainerRaw.extraVolumeMounts }}{{- $volumeMounts = concat $volumeMounts . -}}{{- end }}
{{- $volumes := default (list) $jobContainer.volumes -}}
{{- with $jobContainerRaw.extraVolumes }}{{- $volumes = concat $volumes . -}}{{- end }}
sbatchScript: |
{{ include "soperator-activechecks.renderScript" (dict "path" $spec.sbatchScriptFile "ctx" $ctx) | indent 2 }}
{{- if hasKey $spec "eachWorkerJobs" }}
eachWorkerJobs: {{ $spec.eachWorkerJobs }}
{{- end }}
{{- with $spec.maxNumberOfJobs }}
maxNumberOfJobs: {{ . }}
{{- end }}
jobContainer:
{{- if $workingDir }}
  workingDir: {{ $workingDir | quote }}
{{- end }}
  appArmorProfile: {{ $jobContainer.appArmorProfile }}
  image: {{ tpl $jobContainer.image $ctx | quote }}
{{- with $jobContainer.imagePullPolicy }}
  imagePullPolicy: {{ . }}
{{- end }}
{{- with $jobContainer.imagePullSecrets }}
  imagePullSecrets:
{{ toYaml . | indent 4 }}
{{- end }}
{{- with $jobContainer.command }}
  command:
{{ toYaml . | indent 4 }}
{{- end }}
{{- with $jobContainer.args }}
  args:
{{ toYaml . | indent 4 }}
{{- end }}
{{- if $env }}
  env:
{{ toYaml $env | indent 4 }}
{{- end }}
{{- if $volumeMounts }}
  volumeMounts:
{{ toYaml $volumeMounts | indent 4 }}
{{- end }}
{{- if $volumes }}
  volumes:
{{ toYaml $volumes | indent 4 }}
{{- end }}
mungeContainer:
{{ include "soperator-activechecks.renderMungeContainer" (dict "ctx" $ctx "container" $spec.mungeContainer) | indent 2 }}
{{- end -}}

{{/*
Render k8sJobSpec for an ActiveCheck.
*/}}
{{- define "soperator-activechecks.k8sJobSpec" -}}
{{- $ctx := .ctx -}}
{{- $spec := default dict .check.k8sJobSpec -}}
{{- $jobContainerRaw := default dict $spec.jobContainer -}}
{{- $useCommonVolumeMounts := default true $spec.useCommonVolumeMounts -}}
{{- $useCommonVolumes := default true $spec.useCommonVolumes -}}
{{- $includeCommonEnv := default false $spec.includeCommonEnv -}}
{{- $k8sJobImage := include "soperator-activechecks.slurmImage" (dict "root" $ctx "name" "k8s_check_job" "override" $ctx.Values.images.k8sJob) -}}
{{- $baseContainer := dict "image" $k8sJobImage -}}
{{- $_ := set $baseContainer "imagePullPolicy" $ctx.Values.jobContainer.imagePullPolicy -}}
{{- $_ := set $baseContainer "imagePullSecrets" $ctx.Values.jobContainer.imagePullSecrets -}}
{{- if $useCommonVolumeMounts }}{{- $_ := set $baseContainer "volumeMounts" $ctx.Values.jobContainer.volumeMounts -}}{{- end }}
{{- if $includeCommonEnv }}{{- $_ := set $baseContainer "env" $ctx.Values.jobContainer.env -}}{{- end }}
{{- $jobContainer := mustMerge (omit $jobContainerRaw "extraEnv" "extraVolumeMounts" "extraVolumes") $baseContainer -}}
{{- $env := default (list) $jobContainer.env -}}
{{- $workingDir := default "" $jobContainer.workingDir -}}
{{- with $jobContainerRaw.extraEnv }}{{- $env = concat $env (fromYamlArray (tpl (toYaml .) $ctx)) -}}{{- end }}
{{- if eq $workingDir "/opt/ansible" -}}
  {{- with $ctx.Values.cudaVersion }}{{ $env = concat $env (list (dict "name" "CUDA_VERSION" "value" (printf "%v" .))) -}}{{- end }}
  {{- $env = concat $env (list (dict "name" "NCCL_TESTS_VERSION" "value" (include "soperator-activechecks.ncclTestsVersion" $ctx))) -}}
{{- end -}}
{{- $volumeMounts := default (list) $jobContainer.volumeMounts -}}
{{- with $jobContainerRaw.extraVolumeMounts }}{{- $volumeMounts = concat $volumeMounts . -}}{{- end }}
{{- $volumes := list -}}
{{- if $useCommonVolumes }}{{- $volumes = $ctx.Values.jobContainer.volumes -}}{{- end }}
{{- if $spec.volumes }}{{- $volumes = $spec.volumes -}}{{- end }}
{{- with $spec.extraVolumes }}{{- $volumes = concat $volumes . -}}{{- end }}
{{- $command := $jobContainer.command -}}
{{- if and (not $command) $spec.scriptFile }}
{{- $command = list "bash" "-c" (include "soperator-activechecks.renderScript" (dict "path" $spec.scriptFile "ctx" $ctx)) -}}
{{- end }}
{{- if and (not $command) $spec.pythonScriptFile }}
{{- $command = list "bash" "-c" (printf "python3 - <<'PY'\n%s\nPY" (include "soperator-activechecks.renderScript" (dict "path" $spec.pythonScriptFile "ctx" $ctx))) -}}
{{- end }}
{{- $args := $jobContainer.args -}}
{{- $image := tpl (default $k8sJobImage $jobContainer.image) $ctx }}
jobContainer:
{{- if $workingDir }}
  workingDir: {{ $workingDir | quote }}
{{- end }}
  image: {{ $image | quote }}
{{- with $jobContainer.appArmorProfile }}
  appArmorProfile: {{ . }}
{{- end }}
{{- with $jobContainer.imagePullPolicy }}
  imagePullPolicy: {{ . }}
{{- end }}
{{- with $jobContainer.imagePullSecrets }}
  imagePullSecrets:
{{ toYaml . | indent 4 }}
{{- end }}
{{- if $command }}
  command:
{{ toYaml $command | indent 4 }}
{{- end }}
{{- if $args }}
  args:
{{ toYaml $args | indent 4 }}
{{- end }}
{{- if $env }}
  env:
{{ tpl (toYaml $env) .ctx | indent 4 }}
{{- end }}
{{- if $volumeMounts }}
  volumeMounts:
{{ toYaml $volumeMounts | indent 4 }}
{{- end }}
{{- if $volumes }}
  volumes:
{{ toYaml $volumes | indent 4 }}
{{- end }}
{{- if and $spec.mungeContainer $spec.mungeContainer.enabled }}
mungeContainer:
{{ include "soperator-activechecks.renderMungeContainer" (dict "ctx" $ctx "container" $spec.mungeContainer) | indent 2 }}
{{- end }}
{{- end -}}

{{/*
Compute the hostUsers value for ActiveCheck pods.
If .Values.hostUsers is explicitly set, use it.
Otherwise: true for Kubernetes >= 1.33 (user namespaces stable, explicitly opt into host users), false for < 1.33.
*/}}
{{- define "soperator-activechecks.hostUsers" -}}
{{- if not (kindIs "invalid" .Values.hostUsers) -}}
  {{- .Values.hostUsers -}}
{{- else if semverCompare ">=1.33.0" .Capabilities.KubeVersion.Version -}}
  {{- true -}}
{{- else -}}
  {{- false -}}
{{- end -}}
{{- end -}}

{{/*
Name for the activecheck-waiter ServiceAccount and its RBAC resources.
Prefixed with slurmClusterRefName to support multiple releases in the same namespace.
*/}}
{{- define "soperator-activechecks.waitForChecksName" -}}
{{- printf "%s-activecheck-waiter" .Values.slurmClusterRefName | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Validate that a check does not enable both commentSlurmNode and drainSlurmNode
under `failureReactions` for a single check. Invoke with (dict "name" "<checkKey>" "vals" .Values)
*/}}
{{- define "soperator-activechecks.checkReactionsConflict" -}}
{{- $name := .name -}}
{{- $vals := .vals -}}
{{- if $vals }}
  {{- $checks := index $vals "checks" -}}
  {{- if $checks }}
    {{- $check := index $checks $name -}}
    {{- if $check }}
      {{- $fr := index $check "failureReactions" -}}
      {{- if $fr }}
        {{- $commentVal := default "" (index (default dict (index $fr "commentSlurmNode")) "commentPrefix") -}}
        {{- $drainVal := default "" (index (default dict (index $fr "drainSlurmNode")) "drainReasonPrefix") -}}
        {{- if and (ne $commentVal "") (ne $drainVal "") -}}
          {{- fail (printf "checks.%s.failureReactions: cannot set both commentSlurmNode and drainSlurmNode simultaneously" $name) -}}
        {{- end -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- end -}}
