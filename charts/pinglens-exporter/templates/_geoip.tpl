{{- define "pinglens_exporter.geoipSecretName" -}}
{{- default (printf "%s-geoip" (include "pinglens_exporter.fullname" . | trunc 57 | trimSuffix "-")) .Values.geoip.updater.existingSecret }}
{{- end }}

{{- define "pinglens_exporter.validateGeoip" -}}
{{- $u := .Values.geoip.updater }}
{{- if $u.existingSecret }}
  {{- if or $u.accountId $u.licenseKey }}
    {{- fail "geoip.updater: supply either existingSecret or inline credentials" }}
  {{- end }}
{{- else if not (and (regexMatch "^[1-9][0-9]*$" (toString $u.accountId)) ($u.licenseKey | default "" | toString | trim)) }}
  {{- fail "geoip.updater: provide existingSecret or a positive numeric accountId and a licenseKey" }}
{{- end }}
{{- if or (not $u.accountIdKey) (not $u.licenseKeyKey) (eq $u.accountIdKey $u.licenseKeyKey) }}
  {{- fail "geoip.updater: accountIdKey and licenseKeyKey must be distinct, nonempty Secret keys" }}
{{- end }}
{{- if not (regexMatch "^[1-9][0-9]*$" (toString $u.refreshHours)) }}
  {{- fail "geoip.updater.refreshHours must be a positive whole number of hours" }}
{{- end }}
{{- if and .Values.geoip.databasePath (ne .Values.geoip.databasePath "/usr/share/GeoIP/GeoLite2-ASN.mmdb") }}
  {{- fail "geoip.databasePath must be /usr/share/GeoIP/GeoLite2-ASN.mmdb when geoip.updater.enabled is true" }}
{{- end }}
{{- end }}

{{- define "pinglens_exporter.geoipContainer" -}}
{{- $u := .Values.geoip.updater -}}
image: "{{ $u.image.repository }}:{{ $u.image.tag }}"
imagePullPolicy: {{ $u.image.pullPolicy }}
env:
  - name: GEOIPUPDATE_ACCOUNT_ID_FILE
    value: /run/geoip/account-id
  - name: GEOIPUPDATE_LICENSE_KEY_FILE
    value: /run/geoip/license-key
  - name: GEOIPUPDATE_EDITION_IDS
    value: GeoLite2-ASN
  - name: GEOIPUPDATE_DB_DIR
    value: /usr/share/GeoIP
volumeMounts:
  - name: geoip-credentials
    mountPath: /run/geoip
    readOnly: true
  - name: geoip-data
    mountPath: /usr/share/GeoIP
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities:
    drop: [ALL]
  seccompProfile:
    type: RuntimeDefault
resources:
  {{- toYaml $u.resources | nindent 2 }}
{{- end }}
