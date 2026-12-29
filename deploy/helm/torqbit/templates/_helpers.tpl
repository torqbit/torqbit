{{- define "torqbit.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "torqbit.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else if contains (include "torqbit.name" .) .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name (include "torqbit.name" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "torqbit.labels" -}}
app.kubernetes.io/name: {{ include "torqbit.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "torqbit.selectorLabels" -}}
app.kubernetes.io/name: {{ include "torqbit.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "torqbit.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "torqbit.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- /* Service names have at most 63 characters. */ -}}
{{- define "torqbit.uiName" -}}
{{- printf "%s-ui" (include "torqbit.fullname" . | trunc 60 | trimSuffix "-") -}}
{{- end -}}

{{- define "torqbit.adminSecretName" -}}
{{- default (printf "%s-admin" (include "torqbit.fullname" .)) .Values.ui.adminSecret.name -}}
{{- end -}}

{{- define "torqbit.adminSecretKey" -}}
{{- if .Values.ui.adminSecret.name -}}
{{- .Values.ui.adminSecret.key -}}
{{- else -}}
password
{{- end -}}
{{- end -}}
