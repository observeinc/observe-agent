#!/usr/bin/env bash
# Checks that the agent installed by deploy.sh runs the image under test and exports the demo's
# telemetry. It fails if:
#   - an agent container does not run the image, or restarts at any point while it waits;
#   - any agent counter shows data refused or a failed send. These counters only grow, so the first
#     non-zero value ends the wait;
#   - the forwarder never receives and sends logs, metrics and spans. The demo's services send OTLP to
#     the forwarder's otlp/app-telemetry receiver, which nothing else in the chart sends to, so what that
#     receiver accepts and the Observe exporters behind it send is the demo's telemetry.
# Any failure prints the cluster's state. Needs kubectl and awk.
#
# Environment:
#   AGENT_IMAGE_REPOSITORY, AGENT_IMAGE_TAG   the image the pods must run (required)
#   AGENT_NAMESPACE                            default observe
#   DEMO_NAMESPACE                             default otel-demo
#   VERIFY_TIMEOUT_SECONDS                     how long telemetry may take to flow, default 600
set -euo pipefail

: "${AGENT_IMAGE_REPOSITORY:?}" "${AGENT_IMAGE_TAG:?}"
agent_ns=${AGENT_NAMESPACE:-observe}
demo_ns=${DEMO_NAMESPACE:-otel-demo}
timeout=${VERIFY_TIMEOUT_SECONDS:-600}
expected_image="$AGENT_IMAGE_REPOSITORY:$AGENT_IMAGE_TAG"
selector="app.kubernetes.io/instance=observe-agent"
forwarder_selector="$selector,app.kubernetes.io/name=forwarder"
work=$(mktemp -d)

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

# Every way out with a failure, an explicit fail or a command that set -e stops on, passes here.
on_exit() {
  local status=$?
  rm -rf "$work"
  if [ "$status" -ne 0 ]; then
    diagnostics
  fi
}
trap on_exit EXIT

fail() {
  echo "::error::$*"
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
  | tee "$work/images.txt"
[ -s "$work/images.txt" ] || fail "No agent pods carry $selector"
while IFS=$'\t' read -r pod images _; do
  for image in $images; do
    [ "$image" = "$expected_image" ] || fail "$pod runs $image, not $expected_image"
  done
done < "$work/images.txt"

# The counters restart at zero with the container, so a restart would hide failures it had counted. This
# runs on every pass, so a container that restarts after the first check still fails the run.
check_restarts() {
  local restarted
  restarted=$(kubectl get pods --namespace "$agent_ns" --selector "$selector" \
    --output 'jsonpath={range .items[*]}{.metadata.name}{" "}{range .status.containerStatuses[*]}{.name}{"="}{.restartCount}{" "}{end}{"\n"}{end}') \
    || fail "Could not read the agent pods"
  restarted=$(awk '{ for (i = 2; i <= NF; i++) { split($i, kv, "="); if (kv[2] + 0 > 0) print $1, $i } }' <<< "$restarted")
  [ -z "$restarted" ] || fail "Agent containers restarted: $restarted"
}

# counter <file> <metric name> <label regex>: the sum of the series whose labels match.
counter() {
  awk -v name="$2" -v labels="$3" '
    $0 !~ /^#/ && (index($0, name "{") == 1 || index($0, name " ") == 1) && $0 ~ labels { total += $NF }
    END { printf "%.0f\n", total + 0 }' "$1"
}

scrape() { # scrape <pod> <file>
  kubectl get --raw "/api/v1/namespaces/$agent_ns/pods/$1:8888/proxy/metrics" > "$2"
}

pods() { # pods <selector>
  kubectl get pods --namespace "$agent_ns" --selector "$1" --output name | sed 's|.*/||'
}

# Returns 0 when the forwarder has received and sent all three signals, 1 when it has not yet, and fails
# the run at once when any agent refused or failed to send data.
check_counters() {
  local pod signal name value pending=0
  rm -f "$work"/*.prom
  for pod in $(pods "$selector"); do
    scrape "$pod" "$work/$pod.prom" || { echo "No metrics from $pod yet"; return 1; }
  done
  cat "$work"/*.prom > "$work/all.metrics"
  : > "$work/forwarder.metrics"
  for pod in $(pods "$forwarder_selector"); do
    cat "$work/$pod.prom" >> "$work/forwarder.metrics"
  done
  [ -s "$work/forwarder.metrics" ] || fail "No forwarder pod carries $forwarder_selector"

  for signal in log_records metric_points spans; do
    for name in "otelcol_exporter_send_failed_${signal}_total" "otelcol_receiver_refused_${signal}_total"; do
      value=$(counter "$work/all.metrics" "$name" '.')
      [ "$value" -eq 0 ] || fail "$name is $value across the agent pods: data was refused or dropped"
    done
    value=$(counter "$work/forwarder.metrics" "otelcol_receiver_accepted_${signal}_total" 'receiver="otlp/app-telemetry"')
    echo "  forwarder otlp/app-telemetry accepted $signal: $value"
    [ "$value" -gt 0 ] || pending=1
    value=$(counter "$work/forwarder.metrics" "otelcol_exporter_sent_${signal}_total" 'exporter="[^"]*observe')
    echo "  forwarder Observe exporters sent $signal: $value"
    [ "$value" -gt 0 ] || pending=1
  done
  return "$pending"
}

echo "Waiting up to ${timeout}s for the demo's telemetry to reach Observe"
deadline=$((SECONDS + timeout))
while true; do
  check_restarts
  if check_counters; then
    break
  fi
  [ "$SECONDS" -lt "$deadline" ] || fail "The forwarder did not receive and send the demo's logs, metrics and spans within ${timeout}s"
  sleep 15
done
check_restarts

echo "The agent ran $expected_image, and the demo's logs, metrics and traces were received and sent"
