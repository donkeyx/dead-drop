{{- define "dead-drop.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "dead-drop.fullname" -}}
{{- if .Values.fullnameOverride }}{{ .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}{{ else }}{{ include "dead-drop.name" . }}{{ end }}
{{- end }}

{{- define "dead-drop.labels" -}}
app.kubernetes.io/name: {{ include "dead-drop.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
GOMEMLIMIT at about 90% of the container memory limit, so Go runs GC before the
kernel OOM kills the pod. Only works out Mi and Gi limits, anything else is left unset.
*/}}
{{- define "dead-drop.gomemlimit" -}}
{{- $lim := "" -}}
{{- with ((.Values.resources).limits) -}}
{{- with .memory -}}
{{- $lim = . | toString -}}
{{- end -}}
{{- end -}}
{{- if hasSuffix "Mi" $lim -}}
- name: GOMEMLIMIT
  value: {{ printf "%dMiB" (div (mul (trimSuffix "Mi" $lim | int) 9) 10) }}
{{- else if hasSuffix "Gi" $lim -}}
- name: GOMEMLIMIT
  value: {{ printf "%dMiB" (div (mul (trimSuffix "Gi" $lim | int) 9216) 10) }}
{{- end -}}
{{- end -}}
