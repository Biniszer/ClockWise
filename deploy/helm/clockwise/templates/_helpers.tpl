{{- define "clockwise.image" -}}
{{- $tag := required (printf "images.tags.%s is required: sha-<commit> (D-068)" .name) (index .root.Values.images.tags .name) -}}
{{- if not (regexMatch "^sha-[0-9a-f]{7,40}$" $tag) -}}
{{- fail (printf "images.tags.%s must be sha-<commit> (D-068), got %q" .name $tag) -}}
{{- end -}}
{{- $digest := index .root.Values.images.digests .name -}}
{{- if and (not $digest) (not .root.Values.instance.testData) -}}
{{- fail (printf "images.digests.%s is required: install a published release (D-078)" .name) -}}
{{- end -}}
{{- if and $digest (not (regexMatch "^sha256:[0-9a-f]{64}$" $digest)) -}}
{{- fail (printf "images.digests.%s must be sha256:<64 hex>, got %q" .name $digest) -}}
{{- end -}}
{{ .root.Values.images.registry }}/clockwise-{{ .name }}:{{ $tag }}{{ with $digest }}@{{ . }}{{ end }}
{{- end -}}

{{- define "clockwise.brokers" -}}
{{- if .Values.instance.redpanda -}}
redpanda:9093
{{- else -}}
{{ required "instance.kafkaBrokers is required when instance.redpanda is false" .Values.instance.kafkaBrokers }}
{{- end -}}
{{- end -}}

{{- define "clockwise.kafkaPassword" -}}
{{- required (printf "secrets.kafka.%s" .user) (index (default dict .root.Values.secrets.kafka) .user) -}}
{{- end -}}

{{- define "clockwise.dbEnv" -}}
- name: DB_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ .user | default .service | replace "_" "-" }}.{{ .root.Values.postgres.cluster }}.credentials.postgresql.acid.zalan.do
      key: password
- name: DATABASE_URL
  value: postgres://{{ .user | default .service }}:$(DB_PASSWORD)@{{ .root.Values.postgres.cluster }}:5432/{{ .root.Values.instance.name }}_{{ .service }}?sslmode=require
{{- end -}}

{{- define "clockwise.badgeKeyId" -}}
{{- $h := sha256sum (printf "clockwise-badge-key:%s" .Values.instance.name) -}}
{{- printf "%s-%s-4%s-8%s-%s" (substr 0 8 $h) (substr 8 12 $h) (substr 13 16 $h) (substr 17 20 $h) (substr 20 32 $h) -}}
{{- end -}}


{{- define "clockwise.webOrigin" -}}
{{- if eq (int .Values.gateway.apiPort) 443 -}}
https://{{ .Values.domain }}
{{- else -}}
https://{{ .Values.domain }}:{{ .Values.gateway.apiPort }}
{{- end -}}
{{- end }}

{{- define "clockwise.authUrl" -}}
https://{{ .Values.domain }}:{{ .Values.gateway.authPort }}
{{- end }}

{{- define "clockwise.containerSecurity" -}}
runAsNonRoot: true
readOnlyRootFilesystem: true
allowPrivilegeEscalation: false
capabilities: { drop: [ALL] }
seccompProfile: { type: RuntimeDefault }
{{- end }}
