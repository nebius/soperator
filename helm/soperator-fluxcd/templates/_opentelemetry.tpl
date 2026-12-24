{{/* Helm coalesces nulls in umbrella values before the child chart can use them to disable defaults. */}}
{{- define "soperator-fluxcd.otelCollectorValues" -}}
{{- $values := .values | default dict -}}
{{- if $values.config -}}
  {{- $defaults := .root.Files.Get "files/opentelemetry-disabled-defaults.yaml" | fromYaml -}}
  {{- $values = mustMergeOverwrite (index $defaults .collector) $values -}}
{{- end -}}
{{- $obs := .root.Values.observability -}}
{{- if and (eq .collector "logs") $obs.vmStack.enabled $obs.infinibandAgent.enabled -}}
  {{- $values = mustMergeOverwrite (deepCopy $values) (.root.Files.Get "files/infiniband-agent.yaml" | fromYaml) -}}
  {{/* Profiles replace both lists when adding their public logging token. Append after merging. */}}
  {{- $sys := dict "name" "host-sys" "hostPath" (dict "path" "/sys" "type" "Directory") -}}
  {{- $mount := dict "name" "host-sys" "mountPath" "/host/sys" "readOnly" true -}}
  {{- $_ := set $values "extraVolumes" (append ($values.extraVolumes | default list) $sys) -}}
  {{- $_ := set $values "extraVolumeMounts" (append ($values.extraVolumeMounts | default list) $mount) -}}
{{- end -}}
{{- toYaml $values -}}
{{- end -}}
