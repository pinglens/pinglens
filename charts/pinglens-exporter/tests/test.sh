#!/bin/sh
set -eu

tests_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
chart_dir=$(dirname "$tests_dir")
output=${1:-}
work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT HUP INT TERM

targets="$work_dir/targets.yaml"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

helm lint --strict "$chart_dir" -f "$tests_dir/values-targets.yaml"
helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" > "$targets"

# The exporter reads targets as "host" plus string labels.
grep -Eq '^ +- host: "1\.1\.1\.1"$' "$targets" || fail "target not rendered with host key"
grep -Eq '^ +- host: "8\.8\.8\.8"$' "$targets" || fail "plain target not rendered"
grep -Eq '^ +ping_group: "customer"$' "$targets" || fail "ping_group missing"
grep -Eq '^ +endpoint_fullname: "SITE-D1 192\.0\.2\.10"$' "$targets" || fail "endpoint_fullname missing"
grep -Eq '^ +asn: "64496"$' "$targets" || fail "numeric label not rendered as a string"

# The exporter reloads targets in place: target changes must leave the pod
# template alone, global config changes must roll the pod.
deployment() {
  helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
    --show-only templates/deployment.yaml "$@"
}
deployment > "$work_dir/deployment.yaml"
deployment --set 'targets.extra.targets[0]=192.0.2.20' > "$work_dir/deployment-targets.yaml"
deployment --set config.interval=5s > "$work_dir/deployment-config.yaml"
cmp -s "$work_dir/deployment.yaml" "$work_dir/deployment-targets.yaml" ||
  fail "target change alters the pod template"
cmp -s "$work_dir/deployment.yaml" "$work_dir/deployment-config.yaml" &&
  fail "global config change does not alter the pod template"

# render_fails MESSAGE ARGS...: rendering must fail with MESSAGE.
render_fails() {
  message=$1
  shift
  if helm template pinglens-exporter "$chart_dir" "$@" > /dev/null 2> "$work_dir/error"; then
    return 1
  fi
  grep -Fq "$message" "$work_dir/error"
}
render_fails "pinglens-exporter: no targets configured" ||
  fail "rendered without any targets"
render_fails '"host" is reserved' -f "$tests_dir/values-targets.yaml" \
  --set 'targets.default.targets[1].8\.8\.8\.8.host=x' ||
  fail "rendered a target with a host label"

helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
  --set serviceMonitor.enabled=true,serviceMonitor.labels.release=x \
  --show-only templates/servicemonitor.yaml > "$work_dir/servicemonitor.yaml"
grep -Eq '^kind: ServiceMonitor$' "$work_dir/servicemonitor.yaml" || fail "ServiceMonitor not rendered"
grep -Eq '^    release: x$' "$work_dir/servicemonitor.yaml" || fail "ServiceMonitor labels not merged"
grep -q 'scrapeNativeHistograms' "$work_dir/servicemonitor.yaml" &&
  fail "ServiceMonitor sets scrapeNativeHistograms by default"
helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
  --set serviceMonitor.enabled=true,serviceMonitor.scrapeNativeHistograms=true \
  --show-only templates/servicemonitor.yaml | grep -Eq '^  scrapeNativeHistograms: true$' ||
  fail "ServiceMonitor does not set scrapeNativeHistograms when enabled"

# hosts ARGS...: the target hosts rendered with the test values plus ARGS.
hosts() {
  helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
    --show-only templates/configmap.yaml "$@" |
    sed -nE 's/^ +- host: "(.*)"$/\1/p' | sort | tr '\n' ' '
}
[ "$(hosts --set-json 'excludeTargets=[{"ping_group":"customer"}]')" = "1.1.1.1 8.8.8.8 " ] ||
  fail "excludeTargets did not skip a group by label"
[ "$(hosts --set-json 'excludeTargets=[{"ping_group":"customer","asn":"1"}]')" = "1.1.1.1 192.0.2.10 8.8.8.8 " ] ||
  fail "excludeTargets skipped a target matching only some labels"
[ "$(hosts --set-json 'excludeTargets=[{"host":"8.8.8.8"},{"endpoint_name":"Cloudflare DNS"}]')" = "192.0.2.10 " ] ||
  fail "excludeTargets did not skip by host or by any entry"
render_fails "pinglens-exporter: no targets configured" -f "$tests_dir/values-targets.yaml" \
  --set-json 'excludeTargets=[{"group_title":"Customer"},{"public":"true"}]' ||
  fail "rendered with every target excluded"
render_fails "excludeTargets entries need at least one label" -f "$tests_dir/values-targets.yaml" \
  --set-json 'excludeTargets=[{}]' ||
  fail "rendered with an empty excludeTargets entry"

# Default and external delivery leave all database provisioning to the caller.
grep -Eq 'PINGLENS_EXPORTER_ASN_DB|geoip-|^kind: Secret$|initContainers:' "$targets" &&
  fail "default deployment provisions a database"
external="$work_dir/external.yaml"
deployment --set geoip.databasePath=/data/example.mmdb \
  --set-json 'extraVolumes=[{"name":"custom-db","emptyDir":{}}]' \
  --set-json 'extraVolumeMounts=[{"name":"custom-db","mountPath":"/data","readOnly":true}]' \
  --set-json 'extraInitContainers=[{"name":"custom-init","image":"example/loader:v1"}]' \
  --set-json 'extraContainers=[{"name":"custom-refresh","image":"example/loader:v1"}]' > "$external"
grep -A1 'name: PINGLENS_EXPORTER_ASN_DB' "$external" | grep -Fq 'value: "/data/example.mmdb"' ||
  fail "external exporter path missing"
for field in 'name: custom-db' 'mountPath: /data' 'name: custom-init' 'name: custom-refresh'; do
  grep -Fq "$field" "$external" || fail "external delivery missing $field"
done
grep -Eq 'geoip-init|geoip-update|geoip-data|geoip-credentials|GEOIPUPDATE_' "$external" &&
  fail "external delivery renders managed resources"

managed="$work_dir/managed.yaml"
helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.existingSecret=maxmind \
  --set geoip.updater.accountIdKey=id,geoip.updater.licenseKeyKey=key > "$managed"
grep -q '^kind: Secret$' "$managed" && fail "existing Secret mode creates a Secret"
for field in 'secretName: "maxmind"' 'key: "id"' 'key: "key"' 'optional: true' \
    'fsGroup: 65532' 'sizeLimit: "128Mi"' 'name: geoip-init' 'name: geoip-update'; do
  grep -Fq "$field" "$managed" || fail "managed deployment missing $field"
done
for field in 'image: "ghcr.io/maxmind/geoipupdate:v8.0.0"' 'value: GeoLite2-ASN' \
    'value: /run/geoip/account-id' 'value: /run/geoip/license-key' 'runAsUser: 65532'; do
  [ "$(grep -Fc "$field" "$managed")" = 2 ] || fail "expected $field in both downloaders"
done
exporter="$work_dir/exporter.yaml"
sed -n '/^        - name: pinglens-exporter$/,/^        - name: geoip-update$/p' "$managed" > "$exporter"
grep -A1 'name: PINGLENS_EXPORTER_ASN_DB' "$exporter" |
  grep -Fq 'value: "/usr/share/GeoIP/GeoLite2-ASN.mmdb"' || fail "managed exporter path missing"
grep -A1 'mountPath: /usr/share/GeoIP$' "$exporter" |
  grep -q 'readOnly: true' || fail "exporter needs a read-only database mount"
grep -Eq 'subPath|geoip-credentials|GEOIPUPDATE_|/run/geoip' "$exporter" &&
  fail "exporter receives credentials or pins a database inode"
grep -Fq 'timeout 30 /usr/bin/geoipupdate ||' "$managed" || fail "initial download must fail open"
grep -Fq 'remaining=$((24 * 60))' "$managed" || fail "default refresh must be daily"

inline="$work_dir/inline.yaml"
helm template pinglens-exporter "$chart_dir" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.accountId=123456,geoip.updater.licenseKey=example-key \
  --set geoip.updater.refreshHours=8 > "$inline"
for field in 'kind: Secret' 'secretName: "pinglens-exporter-geoip"' \
    '"account-id": "123456"' '"license-key": "example-key"' 'remaining=$((8 * 60))'; do
  grep -Fq "$field" "$inline" || fail "inline credential mode missing $field"
done
[ "$(grep -Fc 'example-key' "$inline")" = 1 ] || fail "inline key leaked outside the Secret"
for creds in '' ',geoip.updater.accountId=123456' ',geoip.updater.licenseKey=example-key'; do
  render_fails "provide existingSecret or" -f "$tests_dir/values-targets.yaml" \
    --set "geoip.updater.enabled=true$creds" || fail "rendered incomplete inline credentials"
done
render_fails "either existingSecret or inline credentials" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.existingSecret=maxmind,geoip.updater.accountId=123456 ||
  fail "rendered conflicting credential sources"
render_fails "distinct, nonempty Secret keys" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.existingSecret=maxmind,geoip.updater.accountIdKey=license-key ||
  fail "rendered duplicate Secret keys"
render_fails "positive whole number" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.existingSecret=maxmind,geoip.updater.refreshHours=0 ||
  fail "rendered a busy refresh loop"
render_fails "geoip.databasePath must be" -f "$tests_dir/values-targets.yaml" \
  --set geoip.updater.enabled=true,geoip.updater.existingSecret=maxmind,geoip.databasePath=/wrong.mmdb ||
  fail "rendered conflicting managed database path"

if [ -n "$output" ]; then
  cat "$targets" > "$output"
fi
