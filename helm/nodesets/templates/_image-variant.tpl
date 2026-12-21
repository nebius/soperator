{{/* image-release.yaml is generated from the branch release manifest during sync-version. */}}
{{- define "soperator.imageVariant" -}}
{{- $release := .Files.Get "image-release.yaml" | fromYaml -}}
{{- $ubuntu := toString (default $release.defaultUbuntu .Values.ubuntuVersion) -}}
{{- $defaultCuda := required (printf "unsupported Ubuntu %s" $ubuntu) (index $release.cudaByUbuntu $ubuntu) -}}
{{- $cuda := toString (default $defaultCuda .Values.cudaVersion) -}}
{{- $supported := false -}}
{{- range $release.variants -}}
  {{- if and (eq .ubuntu $ubuntu) (eq .cuda $cuda) -}}{{- $supported = true -}}{{- end -}}
{{- end -}}
{{- if not $supported -}}{{- fail (printf "unsupported Ubuntu %s / CUDA %s" $ubuntu $cuda) -}}{{- end -}}
{{- $os := "" -}}
{{- $pyxis := "" -}}
{{- if ne $ubuntu "24.04" -}}
  {{- $os = printf "-ubuntu%s" $ubuntu -}}
  {{- $pyxis = printf "%s-pyxis%s" $os $release.pyxis -}}
{{- end -}}
{{- dict "cuda" $cuda "os" $os "pyxis" $pyxis "tag" $release.tag "registry" $release.registry | toJson -}}
{{- end -}}

{{- define "soperator.variantImages" -}}
{{- $images := deepCopy .images -}}
{{- range $key, $repo := .repositories -}}
  {{- if not (get $images $key) -}}
    {{- $pyxis := has $repo (list "login_sshd" "worker_slurmd" "slurm_check_job") -}}
    {{- $suffix := ternary $.variant.pyxis $.variant.os $pyxis -}}
    {{- $_ := set $images $key (printf "%s/%s:%s%s" $.variant.registry $repo $.variant.tag $suffix) -}}
  {{- end -}}
{{- end -}}
{{- $images | toJson -}}
{{- end -}}
