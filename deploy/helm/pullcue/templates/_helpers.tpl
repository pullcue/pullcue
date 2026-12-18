{{/*
The name of every object: the release's name, so that the release pullcue
gives objects named pullcue.
*/}}
{{- define "pullcue.name" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "pullcue.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "pullcue.labels" -}}
{{ include "pullcue.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/*
The name of the container's port: https when PullCue serves HTTPS itself.
*/}}
{{- define "pullcue.portName" -}}
{{- if .Values.tls.secretName -}}https{{- else -}}http{{- end -}}
{{- end -}}

{{/*
baseURL, which is required. helm lint renders the chart without one, and
logs a fail as information where it would log required as a warning.
*/}}
{{- define "pullcue.baseURL" -}}
{{- if not .Values.baseURL -}}
{{- fail "baseURL is required: the address PullCue is served at, such as https://pullcue.example.com" -}}
{{- end -}}
{{- .Values.baseURL -}}
{{- end -}}
