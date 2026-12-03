#!/usr/bin/env python3
import re
import time
import utils as u

LINUX_STATUS = "observe-agent status"
WINDOWS_STATUS = (
    r'Get-Service ObserveAgent;Set-Location "${Env:Programfiles}\Observe\observe-agent"; '
    "./observe-agent status"
)


def _main_pid(remote_host: u.Host) -> int:
    return int(
        remote_host.run_command(
            "systemctl show --property MainPID --value observe-agent"
        ).stdout.strip()
    )


def _wait_for_new_pid(remote_host: u.Host, old_pid: int, timeout: int = 30) -> int:
    """Waits for systemd to run the service under a different PID than old_pid."""
    for _ in range(timeout):
        pid = _main_pid(remote_host)
        if pid not in (0, old_pid):
            return pid
        time.sleep(1)
    u.die(f"❌ systemd did not start observe-agent again within {timeout}s of pid {old_pid}")


def _require_running(remote_host: u.Host, status_command: str, what: str) -> None:
    if not u.check_status_loop(remote_host, status_command):
        u.die(f"❌ Observe Agent is not running {what}")
    print(f"✅ Observe Agent is running {what}")


def _require_stopped_linux(remote_host: u.Host) -> None:
    state = remote_host.run_command_unsafe("systemctl is-active observe-agent").stdout.strip()
    if state != "inactive":
        u.die(f"❌ The service is {state!r} after stop, not 'inactive'")
    leftover = remote_host.run_command_unsafe("pgrep -x observe-agent")
    if leftover.exited != 1:
        u.die(f"❌ observe-agent processes remain after stop: {leftover.stdout}")
    status = remote_host.run_command_unsafe(LINUX_STATUS).stdout
    if re.search(r"^\s*Status:\s*Running\s*$", status, re.MULTILINE):
        u.die(f"❌ `observe-agent status` still reports the agent running after stop:\n{status}")
    print("✅ The service stopped and left no process behind")


@u.print_test_decorator
def run_test_linux(remote_host: u.Host, env_vars: dict) -> None:
    """
    Stops, starts and restarts the service, kills it, and checks that systemd brings it back
    under a new process that runs as the observe-agent user.
    """
    try:
        _check_linux_lifecycle(remote_host)
    finally:
        # Leaves the service running for later tests, even when an assertion failed.
        remote_host.run_command_unsafe("sudo systemctl start observe-agent")


def _check_linux_lifecycle(remote_host: u.Host) -> None:
    remote_host.run_command("sudo systemctl start observe-agent")
    _require_running(remote_host, LINUX_STATUS, "before the lifecycle test")
    pid = _main_pid(remote_host)

    owner = remote_host.run_command(f"stat -c %U /proc/{pid}").stdout.strip()
    if owner != "observe-agent":
        u.die(f"❌ observe-agent runs as {owner!r}, not 'observe-agent'")
    print("✅ The service runs as the observe-agent user")

    remote_host.run_command("sudo systemctl stop observe-agent")
    _require_stopped_linux(remote_host)

    remote_host.run_command("sudo systemctl start observe-agent")
    _require_running(remote_host, LINUX_STATUS, "after start")
    pid = _main_pid(remote_host)

    remote_host.run_command("sudo systemctl restart observe-agent")
    _require_running(remote_host, LINUX_STATUS, "after restart")
    restarted = _main_pid(remote_host)
    if restarted == pid:
        u.die(f"❌ restart kept process {pid}")
    pid = restarted

    # The unit has Restart=always, so systemd starts the agent again after a SIGKILL.
    remote_host.run_command(f"sudo kill -9 {pid}")
    revived = _wait_for_new_pid(remote_host, pid)
    _require_running(remote_host, LINUX_STATUS, f"after kill -9 of {pid} (now {revived})")

    enabled = remote_host.run_command_unsafe("systemctl is-enabled observe-agent").stdout.strip()
    if enabled != "enabled":
        u.die(f"❌ The service is {enabled!r} after the lifecycle test, not 'enabled'")


def _restore_windows_service(remote_host: u.Host) -> None:
    """Leaves the service running for later tests, even when an assertion failed."""
    remote_host.run_command_unsafe("Start-Service ObserveAgent -WarningAction SilentlyContinue")


@u.print_test_decorator
def run_test_windows(remote_host: u.Host, env_vars: dict) -> None:
    """Stops, starts and restarts the service and checks that no process outlives a stop."""
    try:
        _check_windows_lifecycle(remote_host)
    finally:
        _restore_windows_service(remote_host)


def _check_windows_lifecycle(remote_host: u.Host) -> None:
    # Stop-Service prints a warning while it waits, so the state is read in a separate command.
    stop = "Stop-Service ObserveAgent -WarningAction SilentlyContinue; Start-Sleep -Seconds 2; "
    state = remote_host.run_command(
        stop + "(Get-Service ObserveAgent).Status"
    ).stdout.strip().splitlines()[-1]
    if state != "Stopped":
        u.die(f"❌ The service is {state!r} after stop, not 'Stopped'")
    # An empty result means no process, which run_command would report as a failure.
    leftover = remote_host.run_command_unsafe(
        "Get-Process observe-agent -ErrorAction SilentlyContinue | "
        "ForEach-Object { $_.Id }"
    ).stdout.strip()
    if leftover:
        u.die(f"❌ observe-agent processes remain after stop: {leftover}")
    print("✅ The service stopped and left no process behind")

    remote_host.run_command("Start-Service ObserveAgent")
    _require_running(remote_host, WINDOWS_STATUS, "after start")

    old_pid = remote_host.run_command(
        '(Get-CimInstance Win32_Service -Filter "Name=\'ObserveAgent\'").ProcessId'
    ).stdout.strip()
    remote_host.run_command("Restart-Service ObserveAgent -WarningAction SilentlyContinue")
    _require_running(remote_host, WINDOWS_STATUS, "after restart")
    new_pid = remote_host.run_command(
        '(Get-CimInstance Win32_Service -Filter "Name=\'ObserveAgent\'").ProcessId'
    ).stdout.strip()
    if new_pid == old_pid:
        u.die(f"❌ restart kept process {old_pid}")


@u.print_test_decorator
def run_test_docker(remote_host: u.Host, env_vars: dict) -> None:
    """Restarts the container and checks that the agent runs again."""
    container_id = u.get_docker_container(remote_host)
    started = remote_host.run_command(
        f"sudo docker inspect --format '{{{{.State.StartedAt}}}}' {container_id}"
    ).stdout.strip()
    remote_host.run_command(f"sudo docker restart {container_id}")
    _require_running(
        remote_host,
        f"sudo docker exec {container_id} ./observe-agent status",
        "after restart",
    )
    restarted = remote_host.run_command(
        f"sudo docker inspect --format '{{{{.State.StartedAt}}}}' {container_id}"
    ).stdout.strip()
    if restarted == started:
        u.die(f"❌ The container did not restart: it started at {started} both times")


if __name__ == "__main__":

    env_vars = u.get_env_vars()
    remote_host = u.Host(
        host_ip=env_vars["host"],
        username=env_vars["user"],
        key_file_path=env_vars["key_filename"],
        password=env_vars["password"],
    )

    # Test SSH Connection before starting test of interest
    remote_host.test_conection(int(env_vars["machine_config"]["sleep"]))

    if (
        "redhat" in env_vars["machine_config"]["distribution"]
        or "debian" in env_vars["machine_config"]["distribution"]
    ):
        run_test_linux(remote_host, env_vars)
    elif "windows" in env_vars["machine_config"]["distribution"]:
        run_test_windows(remote_host, env_vars)
    elif "docker" in env_vars["machine_config"]["distribution"]:
        run_test_docker(remote_host, env_vars)
