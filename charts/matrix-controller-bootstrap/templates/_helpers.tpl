{{- define "bootstrap.name" -}}
{{- if eq .Values.mode "registration" -}}
matrix-controller-registration
{{- else if eq .Values.mode "admin" -}}
matrix-controller-bootstrap
{{- else -}}
{{- fail "mode must be registration or admin" -}}
{{- end -}}
{{- end -}}
