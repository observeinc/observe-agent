#!/usr/bin/env bash
# Installs the helm-charts agent chart with the given observe-agent image, then the OpenTelemetry
# Astronomy Shop demo with its telemetry pointed at the agent's forwarder, so the demo's logs, metrics
# and traces go through the image under test to Observe.
#
# The current kubectl context must be a cluster whose nodes can already pull the image (kind: load it
# first). Needs helm, kubectl and yq.
#
# Environment:
#   HELM_CHARTS_DIR          checkout of observeinc/helm-charts (required)
#   AGENT_IMAGE_REPOSITORY   image repository for every agent workload (required)
#   AGENT_IMAGE_TAG          image tag (required)
#   AGENT_IMAGE_PULL_POLICY  default IfNotPresent
#   OBSERVE_URL              collection endpoint, e.g. https://123456789012.collect.observeinc.com (required)
#   OBSERVE_TOKEN            datastream token (required)
#   AGENT_NAMESPACE          default observe
#   DEMO_NAMESPACE           default otel-demo
#   CLUSTER_NAME             k8s.cluster.name of the data in Observe, default observe-agent-nightly-ci
#   DEMO_CHART_VERSION       version of the opentelemetry-demo chart, default below
set -euo pipefail

: "${HELM_CHARTS_DIR:?}" "${AGENT_IMAGE_REPOSITORY:?}" "${AGENT_IMAGE_TAG:?}" "${OBSERVE_URL:?}" "${OBSERVE_TOKEN:?}"
pull_policy=${AGENT_IMAGE_PULL_POLICY:-IfNotPresent}
agent_ns=${AGENT_NAMESPACE:-observe}
demo_ns=${DEMO_NAMESPACE:-otel-demo}
cluster_name=${CLUSTER_NAME:-observe-agent-nightly-ci}
demo_chart_version=${DEMO_CHART_VERSION:-0.43.1}
release=observe-agent

chart="$HELM_CHARTS_DIR/charts/agent"
[ -f "$chart/Chart.yaml" ] || { echo "No agent chart in $chart" >&2; exit 1; }

# Every collector subchart of the agent chart runs the agent image. Setting a value on a subchart the
# chart leaves disabled does nothing.
workloads=$(yq -r '.dependencies[] | select(.name == "opentelemetry-collector") | .alias' "$chart/Chart.yaml")
[ -n "$workloads" ] || { echo "The agent chart lists no opentelemetry-collector subcharts" >&2; exit 1; }
image_args=()
for workload in $workloads; do
  image_args+=(
    --set-string "$workload.image.repository=$AGENT_IMAGE_REPOSITORY"
    --set-string "$workload.image.tag=$AGENT_IMAGE_TAG"
    --set-string "$workload.image.pullPolicy=$pull_policy"
  )
done

# The token goes in a values file, not on the command line.
values=$(mktemp)
trap 'rm -f "$values"' EXIT
chmod 600 "$values"
cat > "$values" <<EOF
observe:
  collectionEndpoint:
    value: "$OBSERVE_URL"
  token:
    create: true
    value: "$OBSERVE_TOKEN"
  traceToken:
    create: true
    value: "$OBSERVE_TOKEN"
cluster:
  name: "$cluster_name"
  deploymentEnvironment:
    name: nightly-ci
EOF

# A fresh Helm knows no repositories, and dependency build fails on one it does not know.
for repository in $(yq -r '.dependencies[].repository' "$chart/Chart.yaml" | sort -u); do
  helm repo add "$(sed 's|^[a-z]*://||; s|[^A-Za-z0-9]|-|g' <<< "$repository")" "$repository" --force-update >/dev/null
done

echo "Installing the agent chart with $AGENT_IMAGE_REPOSITORY:$AGENT_IMAGE_TAG"
helm dependency build "$chart"
helm upgrade --install "$release" "$chart" \
  --namespace "$agent_ns" --create-namespace \
  --values "$values" "${image_args[@]}" \
  --wait --timeout 5m

forwarder="$release-forwarder.$agent_ns.svc.cluster.local"
kubectl get service "$release-forwarder" --namespace "$agent_ns" >/dev/null

# The demo's services send OTLP to $OTEL_COLLECTOR_NAME, so pointing that at the agent's forwarder
# replaces the demo's own collector and the Jaeger, Prometheus, Grafana and OpenSearch backends behind it.
echo "Installing the OpenTelemetry demo $demo_chart_version, sending to $forwarder"
helm repo add open-telemetry https://open-telemetry.github.io/opentelemetry-helm-charts --force-update >/dev/null
helm upgrade --install otel-demo open-telemetry/opentelemetry-demo \
  --version "$demo_chart_version" \
  --namespace "$demo_ns" --create-namespace \
  --set-json "default.envOverrides=[{\"name\":\"OTEL_COLLECTOR_NAME\",\"value\":\"$forwarder\"}]" \
  --set opentelemetry-collector.enabled=false \
  --set jaeger.enabled=false \
  --set prometheus.enabled=false \
  --set grafana.enabled=false \
  --set opensearch.enabled=false \
  --wait --timeout 10m
