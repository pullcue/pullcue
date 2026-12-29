#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Checks what the Helm chart renders. It runs helm template with a handful of
# values, some of them taken from the install pages themselves, and checks
# the output with grep. Then it compares the Helm values table in
# configuration.md with the chart's values.yaml. It needs helm and a POSIX
# shell, and no cluster.
#
# Run it from anywhere: deploy/helm/test.sh
# It stops at the first check that fails and says which one. It writes only
# to a directory of its own under $TMPDIR, which it removes.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
chart=$here/pullcue
pages=$here/../../docs/installation

work=${TMPDIR:-/tmp}/pullcue-helm-test.$$
rm -rf "$work"
mkdir "$work"
trap 'rm -rf "$work"' EXIT
trap 'exit 2' HUP INT TERM

case_name=
fail() {
	printf 'deploy/helm/test.sh: %s: %s\n' "$case_name" "$*" >&2
	exit 1
}

app_version=$(grep '^appVersion: ' "$chart/Chart.yaml") || {
	case_name=Chart.yaml
	fail "no appVersion"
}
app_version=${app_version#appVersion: }
app_version=${app_version#\"}
app_version=${app_version%\"}

# yaml_block PAGE TEXT prints the first yaml block that follows the first
# line of docs/installation/PAGE containing TEXT.
yaml_block() {
	state=find
	while IFS= read -r line; do
		case $state in
		find) case $line in *"$2"*) state=open ;; esac ;;
		open) if [ "$line" = '```yaml' ]; then state=in; fi ;;
		in)
			if [ "$line" = '```' ]; then
				state=done
				break
			fi
			printf '%s\n' "$line"
			;;
		esac
	done <"$pages/$1"
	[ "$state" = done ] || fail "no yaml block after \"$2\" in docs/installation/$1"
}

# render NAME ARG... renders the chart as the release pullcue in the
# namespace pullcue, with helm template's ARGs, and splits the output by
# template into $work/out/. NAME names the case in a failure. Every object is
# named pullcue, but for a service account that $account names.
account=pullcue
render() {
	case_name=$1
	shift
	rm -rf "$work/out"
	mkdir "$work/out"
	if ! helm template pullcue "$chart" --namespace pullcue "$@" >"$work/all.yaml" 2>"$work/err"; then
		fail "helm template failed: $(cat "$work/err")"
	fi
	file=/dev/null
	while IFS= read -r line; do
		case $line in
		---) ;;
		'# Source: pullcue/templates/'*) file=$work/out/${line#'# Source: pullcue/templates/'} ;;
		*) printf '%s\n' "$line" >>"$file" ;;
		esac
	done <"$work/all.yaml"
	if grep -Eq '^kind: (Secret|ConfigMap)$' "$work/all.yaml"; then
		fail "a Secret or a ConfigMap is rendered"
	fi
	for file in "$work"/out/*.yaml; do
		want=pullcue
		case $file in */serviceaccount.yaml) want=$account ;; esac
		if grep '^  name: ' "$file" | grep -qvxF "  name: $want"; then
			fail "an object is not named $want: $(grep '^  name: ' "$file" | grep -vxF "  name: $want")"
		fi
	done
}

# refuses NAME MESSAGE ARG... checks that helm template with ARGs fails and
# says MESSAGE.
refuses() {
	case_name=$1
	message=$2
	shift 2
	if helm template pullcue "$chart" --namespace pullcue "$@" >/dev/null 2>"$work/err"; then
		fail "rendered, but should have failed with \"$message\""
	fi
	grep -qF -- "$message" "$work/err" || fail "failed without saying \"$message\": $(cat "$work/err")"
}

# kinds KIND... checks that the render made exactly these objects, in the
# order Helm gives them.
kinds() {
	got=$(grep '^kind: ' "$work/all.yaml" | while read -r _ kind; do printf '%s ' "$kind"; done)
	got=${got% }
	[ "$got" = "$*" ] || fail "the objects are \"$got\", not \"$*\""
}

# has TEMPLATE LINE... checks that each LINE, indentation included, is a
# whole line of what templates/TEMPLATE rendered.
has() {
	template=$1
	shift
	[ -f "$work/out/$template" ] || fail "templates/$template rendered nothing"
	for line; do
		grep -qxF -- "$line" "$work/out/$template" || fail "templates/$template has no line \"$line\""
	done
}

# lacks TEMPLATE TEXT... checks that no line of templates/TEMPLATE contains
# any TEXT. A template that rendered nothing lacks everything.
lacks() {
	template=$1
	shift
	[ -f "$work/out/$template" ] || return 0
	for text; do
		if grep -qF -- "$text" "$work/out/$template"; then
			fail "templates/$template has \"$text\""
		fi
	done
}

# absent TEMPLATE checks that templates/TEMPLATE rendered nothing.
absent() {
	[ ! -f "$work/out/$1" ] || fail "templates/$1 rendered something"
}

# values TEMPLATE PREFIX [AFTER] prints, in order and separated by spaces,
# the rest of every line of templates/TEMPLATE that starts with PREFIX once
# its indentation is removed. With AFTER, only lines straight after a line
# that is AFTER count.
values() {
	list=
	prev=
	while read -r line; do
		case $line in
		"$2"*)
			if [ $# -lt 3 ] || [ "$prev" = "$3" ]; then
				list="$list ${line#"$2"}"
			fi
			;;
		esac
		prev=$line
	done <"$work/out/$1"
	printf '%s\n' "${list# }"
}

# block TEMPLATE LINE prints, in order and separated by spaces, the lines of
# templates/TEMPLATE nested under its first line that is LINE, without their
# indentation.
block() {
	list=
	found=
	indent=${2%%[! ]*}
	while IFS= read -r line; do
		if [ -z "$found" ]; then
			[ "$line" != "$2" ] || found=yes
			continue
		fi
		case $line in
		"$indent "*) list="$list ${line#"${line%%[! ]*}"}" ;;
		*) break ;;
		esac
	done <"$work/out/$1"
	printf '%s\n' "${list# }"
}

# env_names prints the names of the container's env entries, in order.
env_names() {
	list=
	prev=
	while read -r line; do
		case $line in
		'value: '*)
			case $prev in
			'- name: '*) list="$list ${prev#'- name: '}" ;;
			esac
			;;
		esac
		prev=$line
	done <"$work/out/deployment.yaml"
	printf '%s\n' "${list# }"
}

# expect WHAT GOT WANT
expect() {
	[ "$2" = "$3" ] || fail "$1 are \"$2\", not \"$3\""
}

base=https://pullcue.example.com

# The defaults, with the one required value.
render "the defaults with only baseURL" --set baseURL=$base
kinds ServiceAccount PersistentVolumeClaim Service Deployment
absent ingress.yaml
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL"
has deployment.yaml \
	'              value: "https://pullcue.example.com"' \
	'          image: "ghcr.io/pullcue/pullcue:'"$app_version"'"' \
	'  replicas: 1' \
	'    type: Recreate'
# Kubernetes refuses Recreate with rollingUpdate set.
lacks deployment.yaml rollingUpdate
expect "the Secrets loaded" "$(values deployment.yaml 'name: ' '- secretRef:')" "pullcue-setup pullcue-github pullcue-slack"
expect "the Secrets' optional flags" "$(values deployment.yaml 'optional: ')" "true true true"
expect "the probes' paths" "$(values deployment.yaml 'path: ')" "/healthz /healthz /healthz"
expect "the probes' schemes" "$(values deployment.yaml 'scheme: ')" "HTTP HTTP HTTP"
expect "the probes' ports" "$(values deployment.yaml 'port: ')" "http http http"
has deployment.yaml \
	'      serviceAccountName: pullcue' \
	'      automountServiceAccountToken: false' \
	'              containerPort: 8080' \
	'              mountPath: /data' \
	'            claimName: pullcue' \
	'            limits:' \
	'              memory: 512Mi' \
	'            requests:' \
	'              memory: 64Mi'
expect "the CPU settings, a request and no limit" "$(values deployment.yaml 'cpu: ')" "10m"
lacks deployment.yaml annotations: PULLCUE_GITHUB_OWNER PULLCUE_GITHUB_HOST PULLCUE_TLS /tls nodeSelector tolerations
# The whole of both security contexts, which pass the restricted Pod Security
# Standard.
pod_security="fsGroup: 65532 runAsGroup: 65532 runAsNonRoot: true runAsUser: 65532 seccompProfile: type: RuntimeDefault"
container_security="allowPrivilegeEscalation: false capabilities: drop: - ALL readOnlyRootFilesystem: true"
expect "the pod's security settings" "$(block deployment.yaml '      securityContext:')" "$pod_security"
expect "the container's security settings" "$(block deployment.yaml '          securityContext:')" "$container_security"
has persistentvolumeclaim.yaml '    - ReadWriteOnce' '      storage: 1Gi'
lacks persistentvolumeclaim.yaml storageClassName
has service.yaml '      port: 8080' '      targetPort: http'
selector="app.kubernetes.io/name: pullcue app.kubernetes.io/instance: pullcue"
expect "the pod's labels" "$(block deployment.yaml '      labels:')" "$selector"
expect "the Deployment's selector labels" "$(block deployment.yaml '    matchLabels:')" "$selector"
expect "the Service's selector labels" "$(block service.yaml '  selector:')" "$selector"
has serviceaccount.yaml 'automountServiceAccountToken: false'
lacks serviceaccount.yaml annotations:

refuses "no baseURL" "baseURL is required"
refuses "persistence on with two replicas" "replicaCount is above 1 while persistence.enabled is true" \
	--set baseURL=$base --set replicaCount=2
refuses "an Ingress with a baseURL that is not an address" "baseURL must be a full address" \
	--set baseURL=pullcue.example.com --set ingress.enabled=true

# The values.yaml of kubernetes.md.
case_name="kubernetes.md's values"
yaml_block kubernetes.md 'Save this as `values.yaml`' >"$work/page.yaml"
render "kubernetes.md's values" --values "$work/page.yaml"
kinds ServiceAccount PersistentVolumeClaim Service Deployment Ingress
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_GITHUB_OWNER PULLCUE_LOG_FORMAT"
has deployment.yaml '              value: "example-org"' '              value: "json"'
has ingress.yaml \
	'  ingressClassName: nginx' \
	'    cert-manager.io/cluster-issuer: letsencrypt' \
	'        - "pullcue.example.com"' \
	'      secretName: pullcue-tls' \
	'    - host: "pullcue.example.com"'
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup"
expect "the Ingress's path types" "$(values ingress.yaml 'pathType: ')" "Prefix Prefix"
expect "the Ingress's services" "$(values ingress.yaml 'name: ' 'service:')" "pullcue pullcue"
expect "the Ingress's ports" "$(values ingress.yaml 'number: ')" "8080 8080"
expect "the Ingress's hosts" "$(values ingress.yaml '- host: ')" '"pullcue.example.com"'

# The status page. The Ingress routes it only when PullCue itself asks for a
# sign-in, and the render with neither variable, above, does not.
render "PULLCUE_STATUS_GITHUB_TEAM" --values "$work/page.yaml" \
	--set settings.PULLCUE_STATUS_GITHUB_TEAM=acme/platform
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_GITHUB_OWNER PULLCUE_LOG_FORMAT PULLCUE_STATUS_GITHUB_TEAM"
has deployment.yaml '              value: "acme/platform"'
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup /status"
expect "the Ingress's path types" "$(values ingress.yaml 'pathType: ')" "Prefix Prefix Prefix"
expect "the Ingress's services" "$(values ingress.yaml 'name: ' 'service:')" "pullcue pullcue pullcue"
expect "the Ingress's ports" "$(values ingress.yaml 'number: ')" "8080 8080 8080"

render "PULLCUE_STATUS_GITHUB_TEAM with PULLCUE_STATUS_BEHIND_PROXY false" --values "$work/page.yaml" \
	--set-string 'settings.PULLCUE_STATUS_GITHUB_TEAM=*' --set-string settings.PULLCUE_STATUS_BEHIND_PROXY=false
has deployment.yaml '              value: "*"' '              value: "false"'
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup /status"

render "an empty PULLCUE_STATUS_GITHUB_TEAM" --values "$work/page.yaml" \
	--set settings.PULLCUE_STATUS_GITHUB_TEAM=
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup"

render "PULLCUE_STATUS_BEHIND_PROXY" --values "$work/page.yaml" \
	--set settings.PULLCUE_STATUS_BEHIND_PROXY=true
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_GITHUB_OWNER PULLCUE_LOG_FORMAT PULLCUE_STATUS_BEHIND_PROXY"
has deployment.yaml '              value: "true"'
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup"

# PullCue does not start with both, but a pod from before the change may still
# be serving the page without a sign-in.
render "both of the status page's variables" --values "$work/page.yaml" \
	--set settings.PULLCUE_STATUS_GITHUB_TEAM=acme/platform --set settings.PULLCUE_STATUS_BEHIND_PROXY=true
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup"

# The Ingress that kubernetes.md has people make for the status page goes to
# the chart's Service.
case_name="kubernetes.md's Ingress for the status page"
yaml_block kubernetes.md 'Make a second Ingress' >"$work/out/status-ingress.yaml"
expect "its paths" "$(values status-ingress.yaml '- path: ')" "/status"
expect "its services" "$(values status-ingress.yaml 'name: ' 'service:')" "$(values service.yaml 'name: ' 'metadata:')"
expect "its ports" "$(values status-ingress.yaml 'number: ')" "$(values service.yaml 'port: ')"

# secrets-doppler.md adds its values to kubernetes.md's.
case_name="secrets-doppler.md's values"
yaml_block secrets-doppler.md 'Add this to your `values.yaml`' >"$work/doppler.yaml"
render "secrets-doppler.md's values" --values "$work/page.yaml" --values "$work/doppler.yaml"
expect "the Secrets loaded" "$(values deployment.yaml 'name: ' '- secretRef:')" "pullcue-setup pullcue-doppler"
expect "the Secrets' optional flags" "$(values deployment.yaml 'optional: ')" "true true"
has deployment.yaml '    secrets.doppler.com/reload: "true"'
expect "the reload annotations" "$(grep -c 'secrets.doppler.com/reload' "$work/out/deployment.yaml")" 1

case_name="secrets-doppler.md without the setup token"
yaml_block secrets-doppler.md 'out of the list in `values.yaml`' >"$work/doppler-done.yaml"
render "secrets-doppler.md without the setup token" \
	--values "$work/page.yaml" --values "$work/doppler.yaml" --values "$work/doppler-done.yaml"
expect "the Secrets loaded" "$(values deployment.yaml 'name: ' '- secretRef:')" "pullcue-doppler"

render "no secretNames" --set baseURL=$base --set-json 'secretNames=[]'
lacks deployment.yaml envFrom secretRef

# PullCue serving HTTPS itself.
render "tls.secretName" --set baseURL=$base --set tls.secretName=pullcue-serving
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_TLS_CERT_FILE PULLCUE_TLS_KEY_FILE"
has deployment.yaml \
	'              value: /tls/tls.crt' \
	'              value: /tls/tls.key' \
	'            secretName: pullcue-serving' \
	'              mountPath: /tls' \
	'              readOnly: true' \
	'            - name: https'
expect "the probes' schemes" "$(values deployment.yaml 'scheme: ')" "HTTPS HTTPS HTTPS"
expect "the probes' ports" "$(values deployment.yaml 'port: ')" "https https https"
has service.yaml '    - name: https' '      targetPort: https'

# The metrics, on a port of their own that the Ingress leaves out.
render "metrics.enabled" --values "$work/page.yaml" --set metrics.enabled=true
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_GITHUB_OWNER PULLCUE_LOG_FORMAT PULLCUE_METRICS_LISTEN_ADDR"
has deployment.yaml '              value: ":9090"' '            - name: metrics' '              containerPort: 9090'
expect "the Service's ports" "$(values service.yaml 'port: ')" "8080 9090"
expect "the Service's target ports" "$(values service.yaml 'targetPort: ')" "http metrics"
expect "the Ingress's paths" "$(values ingress.yaml '- path: ')" "/github/ /setup"
expect "the Ingress's ports" "$(values ingress.yaml 'number: ')" "8080 8080"
# The examples find the pod and the Service by the labels the chart gives them.
for kind in ServiceMonitor PodMonitoring; do
	case_name="metrics.md's $kind"
	yaml_block metrics.md "create a \`$kind\`" >"$work/out/monitor.yaml"
	expect "its labels" "$(block monitor.yaml '    matchLabels:')" "$selector"
	has monitor.yaml '    - port: metrics' '  namespace: pullcue'
done
render "metrics.port" --set baseURL=$base --set metrics.enabled=true --set metrics.port=9191
has deployment.yaml '              value: ":9191"' '              containerPort: 9191'
has service.yaml '      port: 9191' '      targetPort: metrics'
render "the metrics off" --set baseURL=$base
lacks deployment.yaml metrics METRICS
lacks service.yaml metrics

# configuration.md's values for more than one copy.
case_name="configuration.md's values for more than one copy"
yaml_block configuration.md 'To have no gap at all' >"$work/copies.yaml"
render "configuration.md's values for more than one copy" --set baseURL=$base --values "$work/copies.yaml"
kinds ServiceAccount Service Deployment
has deployment.yaml '  replicas: 2' '    type: RollingUpdate' '              value: "firestore://my-project"'
# The release owns these, so that an upgrade that turns persistence on
# removes them.
has deployment.yaml '    rollingUpdate:' '      maxSurge: 25%' '      maxUnavailable: 25%'
expect "the env entries" "$(env_names)" "PULLCUE_BASE_URL PULLCUE_STORE_URL"
lacks deployment.yaml Recreate /data persistentVolumeClaim volumes: volumeMounts:

# Every other value.
cat >"$work/others.yaml" <<'EOF'
baseURL: https://pullcue.example.com:8443/
github:
  owner: example-org
  host: github.example.com
secretNames:
  - first
  - second
settings:
  PULLCUE_REACTIONS_MERGED: rocket
  # A number must reach env as a string.
  PULLCUE_REACTIONS_CLOSED: 100
image:
  repository: registry.example.com/pullcue
  tag: "1.2.3"
persistence:
  size: 5Gi
  storageClass: fast
ingress:
  enabled: true
deploymentAnnotations:
  example.com/deployment: "yes"
podAnnotations:
  example.com/pod: "yes"
serviceAccount:
  annotations:
    iam.gke.io/gcp-service-account: pullcue@my-project.iam.gserviceaccount.com
resources:
  requests:
    cpu: 50m
  limits:
    memory: 128Mi
extraVolumes:
  - name: extra
    secret:
      secretName: extra-files
extraVolumeMounts:
  - name: extra
    mountPath: /extra
    readOnly: true
EOF
render "every other value" --values "$work/others.yaml"
kinds ServiceAccount PersistentVolumeClaim Service Deployment Ingress
expect "the env entries" "$(env_names)" \
	"PULLCUE_BASE_URL PULLCUE_GITHUB_OWNER PULLCUE_GITHUB_HOST PULLCUE_REACTIONS_CLOSED PULLCUE_REACTIONS_MERGED"
has deployment.yaml \
	'              value: "https://pullcue.example.com:8443/"' \
	'              value: "github.example.com"' \
	'              value: "100"' \
	'              value: "rocket"' \
	'          image: "registry.example.com/pullcue:1.2.3"' \
	'    example.com/deployment: "yes"' \
	'        example.com/pod: "yes"' \
	'              cpu: 50m' \
	'            limits:' \
	'              memory: 128Mi' \
	'        - name: extra' \
	'            secretName: extra-files' \
	'            - mountPath: /extra' \
	'              mountPath: /data'
expect "the Secrets loaded" "$(values deployment.yaml 'name: ' '- secretRef:')" "first second"
has persistentvolumeclaim.yaml '      storage: 5Gi' '  storageClassName: "fast"'
has serviceaccount.yaml '    iam.gke.io/gcp-service-account: pullcue@my-project.iam.gserviceaccount.com'
expect "the Ingress's hosts" "$(values ingress.yaml '- host: ')" '"pullcue.example.com"'
lacks ingress.yaml ingressClassName tls: annotations:

# image WANT ARG... checks the image that helm template with ARGs gives.
image() {
	want_image=$1
	shift
	render "the image with $*" --set baseURL=$base "$@"
	expect "the images" "$(values deployment.yaml 'image: ')" "\"$want_image\""
}
digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
image "registry.example.com/pullcue/pullcue:$app_version" --set image.registry=registry.example.com
image "registry.example.com/a/b/pullcue/pullcue:$app_version" --set image.registry=registry.example.com/a/b/
image "localhost:5000/pullcue/pullcue:$app_version" --set image.registry=localhost:5000
image "ghcr.io/pullcue/pullcue:$app_version" --set image.repository=ghcr.io/pullcue/pullcue
image "registry.example.com:5000/a/pullcue:$app_version" --set image.repository=registry.example.com:5000/a/pullcue
# The registry is never in the image twice.
image "ghcr.io/pullcue/pullcue:$app_version" --set image.registry=ghcr.io
image "ghcr.io/pullcue/pullcue:$app_version" --set image.registry=ghcr.io --set image.repository=pullcue/pullcue
image "registry.example.com/a/pullcue:$app_version" \
	--set image.registry=registry.example.com/a --set image.repository=registry.example.com/a/pullcue
image "registry.example.com/a/pullcue:$app_version" \
	--set image.registry=registry.example.com --set image.repository=localhost/a/pullcue
image "registry.example.com/a/pullcue:$app_version" \
	--set image.registry=registry.example.com --set image.repository=other.example.com:5000/a/pullcue
image "registry.example.com/a/ab/pullcue:$app_version" \
	--set image.registry=registry.example.com/a --set image.repository=registry.example.com/ab/pullcue
image "registry.example.com/a/pullcue:$app_version" \
	--set image.registry=registry.example.com --set image.repository=mirror:5000/a/pullcue
image "ghcr.io/pullcue/pullcue@$digest" --set image.digest=$digest
image "registry.example.com/pullcue/pullcue@$digest" \
	--set image.registry=registry.example.com --set image.tag=1.2.3 --set image.digest=$digest
image "ghcr.io/pullcue/pullcue:1.2.3@$digest" --set image.tag=1.2.3@$digest

# The service account.
account=firestore-user
render "serviceAccount.name" --set baseURL=$base --set serviceAccount.name=$account
kinds ServiceAccount PersistentVolumeClaim Service Deployment
has serviceaccount.yaml "  name: $account"
has deployment.yaml "      serviceAccountName: $account"
render "serviceAccount.create false with a name" --set baseURL=$base \
	--set serviceAccount.create=false --set serviceAccount.name=$account
kinds PersistentVolumeClaim Service Deployment
has deployment.yaml "      serviceAccountName: $account"
account=pullcue
render "serviceAccount.create false without a name" --set baseURL=$base --set serviceAccount.create=false
kinds PersistentVolumeClaim Service Deployment
has deployment.yaml '      serviceAccountName: pullcue'

# Labels, scheduling and security settings.
cat >"$work/pod.yaml" <<'EOF'
baseURL: https://pullcue.example.com
podLabels:
  example.com/team: platform
nodeSelector:
  example.com/pool: tools
tolerations:
  - key: example.com/dedicated
    operator: Exists
    effect: NoSchedule
podSecurityContext:
  runAsUser: 1234
  fsGroup: null
securityContext:
  readOnlyRootFilesystem: false
EOF
render "labels, scheduling and security settings" --values "$work/pod.yaml"
expect "the pod's labels" "$(block deployment.yaml '      labels:')" "$selector example.com/team: platform"
expect "the Deployment's selector labels" "$(block deployment.yaml '    matchLabels:')" "$selector"
expect "the Service's selector labels" "$(block service.yaml '  selector:')" "$selector"
expect "the node selector" "$(block deployment.yaml '      nodeSelector:')" "example.com/pool: tools"
expect "the tolerations" "$(block deployment.yaml '      tolerations:')" \
	"- effect: NoSchedule key: example.com/dedicated operator: Exists"
# What is set is merged with the defaults, and null removes a default.
expect "the pod's security settings" "$(block deployment.yaml '      securityContext:')" \
	"runAsGroup: 65532 runAsNonRoot: true runAsUser: 1234 seccompProfile: type: RuntimeDefault"
expect "the container's security settings" "$(block deployment.yaml '          securityContext:')" \
	"allowPrivilegeEscalation: false capabilities: drop: - ALL readOnlyRootFilesystem: false"

render "no security settings" --set baseURL=$base \
	--set-json podSecurityContext=null --set-json securityContext=null
lacks deployment.yaml securityContext

render "podLabels null" --set baseURL=$base --set-json podLabels=null
expect "the pod's labels" "$(block deployment.yaml '      labels:')" "$selector"
for label in app.kubernetes.io/name app.kubernetes.io/instance; do
	refuses "podLabels with $label" "podLabels cannot set $label" \
		--set baseURL=$base --set-json "podLabels={\"$label\":\"other\"}"
done

# The Helm values table in configuration.md and the chart's values.yaml name
# the same values, both ways. A row may name two, separated by a comma. A
# value in the table is where the walk into values.yaml stops: what is below
# it, such as resources' default requests, is its content, not a value of
# its own.
case_name="configuration.md's Helm values and values.yaml"
state=find
while IFS= read -r line; do
	case $state in
	find) if [ "$line" = '## Helm values' ]; then state=in; fi ;;
	in)
		case $line in
		'#'*) break ;;
		'| `'*)
			cell=${line#'| '}
			cell=${cell%%' |'*}
			while :; do
				case $cell in
				*'`'*'`'*)
					cell=${cell#*'`'}
					printf '%s\n' "${cell%%'`'*}"
					cell=${cell#*'`'}
					;;
				*) break ;;
				esac
			done
			;;
		esac
		;;
	esac
done <"$pages/configuration.md" >"$work/table"
[ -s "$work/table" ] || fail "docs/installation/configuration.md has no Helm values table under \"## Helm values\""

# Every key of values.yaml, as a dotted path, in order.
k0= k1= k2=
while IFS= read -r line; do
	indent=${line%%[! ]*}
	rest=${line#"$indent"}
	case $rest in '' | '#'* | '- '*) continue ;; esac
	key=${rest%%:*}
	case $key in
	"$rest" | *[!A-Za-z0-9]*) fail "values.yaml has a line this check cannot read: \"$line\"" ;;
	esac
	case ${#indent} in
	0) k0=$key path=$key ;;
	2) k1=$key path=$k0.$key ;;
	4) k2=$key path=$k0.$k1.$key ;;
	6) path=$k0.$k1.$k2.$key ;;
	*) fail "values.yaml is nested deeper than this check reads: \"$line\"" ;;
	esac
	printf '%s\n' "$path"
done <"$chart/values.yaml" >"$work/paths"

# Leave out what is below a value of the table, then every path that has
# another below it.
while IFS= read -r path; do
	below=
	while IFS= read -r value; do
		case $path in "$value".*) below=yes ;; esac
	done <"$work/table"
	[ -n "$below" ] || printf '%s\n' "$path"
done <"$work/paths" >"$work/kept"
while IFS= read -r path; do
	parent=
	while IFS= read -r other; do
		case $other in "$path".*) parent=yes ;; esac
	done <"$work/kept"
	[ -n "$parent" ] || printf '%s\n' "$path"
done <"$work/kept" >"$work/chart-values"

differences=
while IFS= read -r value; do
	grep -qxF -- "$value" "$work/chart-values" ||
		differences="$differences
  docs/installation/configuration.md's Helm values table lists $value, and deploy/helm/pullcue/values.yaml has no such value"
done <"$work/table"
while IFS= read -r value; do
	grep -qxF -- "$value" "$work/table" ||
		differences="$differences
  deploy/helm/pullcue/values.yaml has the value $value, and docs/installation/configuration.md's Helm values table does not list it"
done <"$work/chart-values"
[ -z "$differences" ] || fail "the page and the chart differ:$differences"

echo "deploy/helm/test.sh: all checks passed"
