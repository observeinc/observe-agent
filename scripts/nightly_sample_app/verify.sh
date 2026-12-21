#!/usr/bin/env bash
# Checks that the agent installed by deploy.sh runs the image under test and exports the demo's
# telemetry: every pod runs the image, nothing restarted, and the agent's own counters show logs, metrics
# and spans received and sent to Observe with no failed sends. Needs kubectl and awk.
#
# Environment:
#   AGENT_IMAGE_REPOSITORY, AGENT_IMAGE_TAG   the image the pods must run (required)
#   AGENT_NAMESPACE                            default observe
#   DEMO_NAMESPACE                             default otel-demo
#   VERIFY_TIMEOUT_SECONDS                     how long telemetry may take to flow, default 600
#   METRICS_FIXTURE_DIR                        test only: read <pod>.prom from here, not the cluster
set -euo pipefail

: "${AGENT_IMAGE_REPOSITORY:?}" "${AGENT_IMAGE_TAG:?}"
agent_ns=${AGENT_NAMESPACE:-observe}
demo_ns=${DEMO_NAMESPACE:-otel-demo}
timeout=${VERIFY_TIMEOUT_SECONDS:-600}
expected_image="$AGENT_IMAGE_REPOSITORY:$AGENT_IMAGE_TAG"
selector="app.kubernetes.io/instance=observe-agent"

diagnostics() {
  echo "::group::Diagnostics"
  kubectl get pods --all-namespaces -o wide || true
  for pod in $(kubectl get pods --namespace "$agent_ns" --output name 2>/dev/null); do
    echo "--- describe $pod"
    kubectl describe --namespace "$agent_ns" "$pod" | tail -40 || true
    echo "--- logs $pod"
    kubectl logs --namespace "$agent_ns" "$pod" --all-containers --tail 80 || true
  done
  echo "::endgroup::"
}
fail() {
  echo "::error::$*"
  diagnostics
  exit 1
}

echo "Waiting for the agent and the demo to be ready"
kubectl wait --namespace "$agent_ns" --for=condition=Ready pod --selector "$selector" --timeout 300s \
  || fail "The agent pods are not ready"
kubectl wait --namespace "$demo_ns" --for=condition=Available deployment --all --timeout 600s \
  || fail "The demo deployments are not available"

# 1. Every agent container runs the image under test, not the chart's pinned one.
echo "Agent containers:"
kubectl get pods --namespace "$agent_ns" --selector "$selector" \
  --output 'jsonpath={range .items[*]}{.metadata.name}{"\t"}{range .spec.containers[*]}{.image}{" "}{end}{"\t"}{range .status.containerStatuses[*]}{.imageID}{" "}{end}{"\n"}{end}' \
  | tee /tmp/agent-images.txt
[ -s /tmp/agent-images.txt ] || fail "No agent pods carry $selector"
while IFS=$'\t' read -r pod images _; do
  for image in $images; do
    [ "$image" = "$expected_image" ] || fail "$pod runs $image, not $expected_image"
  done
done < /tmp/agent-images.txt

# 2. Nothing restarted.
restarts=$(kubectl get pods --namespace "$agent_ns" --selector "$selector" \
  --output 'jsonpath={range .items[*]}{range .status.containerStatuses[*]}{.restartCount}{"\n"}{end}{end}' \
  | awk '{ total += $1 } END { print total + 0 }')
[ "$restarts" -eq 0 ] || fail "Agent containers restarted $restarts times"

# 3. The agent's own counters, summed over every agent pod, show the demo's telemetry received, sent
#    and not dropped.
counter() { # counter <metrics file> <metric name>: the sum over all series
  awk -v name="$2" '$0 !~ /^#/ && (index($0, name "{") == 1 || index($0, name " ") == 1) { total += $NF } END { printf "%.0f\n", total + 0 }' "$1"
}

scrape() { # scrape <pod> <file>
  if [ -n "${METRICS_FIXTURE_DIR:-}" ]; then
    cp "$METRICS_FIXTURE_DIR/$1.prom" "$2"
  else
    kubectl get --raw "/api/v1/namespaces/$agent_ns/pods/$1:8888/proxy/metrics" > "$2"
  fi
}

check_counters() {
  local dir pod
  dir=$(mktemp -d)
  trap 'rm -rf "$dir"' RETURN
  for pod in $(kubectl get pods --namespace "$agent_ns" --selector "$selector" --output name | sed 's|.*/||'); do
    scrape "$pod" "$dir/$pod.prom" || { echo "No metrics from $pod yet"; return 1; }
  done
  cat "$dir"/*.prom > "$dir/all.prom"
  local ok=0 name value
  for signal in log_records metric_points spans; do
    for stage in receiver_accepted exporter_sent; do
      name="otelcol_${stage}_${signal}_total"
      value=$(counter "$dir/all.prom" "$name")
      echo "  $name = $value"
      [ "$value" -gt 0 ] || ok=1
    done
    for name in "otelcol_exporter_send_failed_${signal}_total" "otelcol_receiver_refused_${signal}_total"; do
      value=$(counter "$dir/all.prom" "$name")
      echo "  $name = $value"
      [ "$value" -eq 0 ] || ok=1
    done
  done
  return "$ok"
}

echo "Waiting up to ${timeout}s for the demo's telemetry to reach Observe"
deadline=$((SECONDS + timeout))
until check_counters; do
  [ "$SECONDS" -lt "$deadline" ] || fail "The agent's counters never showed all three signals received and sent with no failures"
  sleep 15
done

echo "The agent ran $expected_image, and the demo's logs, metrics and traces were received and sent"
