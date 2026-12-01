#!/usr/bin/env python3
import os
import sys
import re
import time
import pprint
import utils as u


@u.print_test_decorator
def run_test_windows(remote_host: u.Host, env_vars: dict) -> None:
    """
    Test to check if observe-agent is running correctly

    Args:
        remote_host (Host): instance to ssh into
        env_vars (dict): environment variables passed into for testing

    """

    # status
    start_command = r".\start_agent_windows.ps1"
    status_command = r'Get-Service ObserveAgent;Set-Location "${Env:Programfiles}\Observe\observe-agent"; ./observe-agent status'

    # Get windows home dir paths for consistency
    home_dir = r"/C:/Users/{}".format(env_vars["user"])  # for user in sftp

    # Find start agent script path
    current_script_dir = os.path.dirname(os.path.abspath(__file__))
    ps_installation_script_path = os.path.join(
        current_script_dir, "start_agent_windows.ps1"
    )

    # Copy start_agent powershell installation script to remote host home dir
    remote_host.put_file(
        local_path=ps_installation_script_path, remote_path=home_dir
    )  # Eg: sftp to /C:/Users/Adminstrator/install_windows.ps1
    # Stop an agent an earlier test started, so the event log after `since` holds only this start.
    # Stop-Service prints a warning while it waits, so the time is the last line.
    stopped = remote_host.run_command(
        "Stop-Service ObserveAgent -ErrorAction SilentlyContinue -WarningAction SilentlyContinue; "
        "Start-Sleep -Seconds 2; Get-Date -Format 'yyyy-MM-dd HH:mm:ss'"
    ).stdout.strip()
    since = stopped.splitlines()[-1].strip() if stopped else ""
    if not re.fullmatch(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}", since):
        u.die(f"❌ Could not read the time on the host: {stopped!r}")
    # Run start_agent script
    result = remote_host.run_command(start_command)
    u.print_remote_result(result)

    if (
        result.stderr
    ):  # Powershell script failure does not cause command failure as the installation command succeeds so we need to check the stderr
        raise RuntimeError("❌ Error in start_agent_windows.ps1 powershell script")

    # Check Agent Status
    agent_status = u.check_status_loop(remote_host, status_command)
    if not agent_status:
        u.die("❌ Error in Observe Agent Status Test ")

    check_windows_config_heartbeat(remote_host)

    # The service logs to the Application event log under its service name.
    def fetch_event_log() -> str:
        result = remote_host.run_command_unsafe(
            "Get-EventLog -LogName Application -Source ObserveAgent -After ([datetime]'{}') | "
            "Sort-Object Index | ForEach-Object {{ $_.ReplacementStrings -join ' ' }}".format(since)
        )
        if not result.stdout.strip():
            # "No matches found" is expected until the agent logs; anything else is the cause.
            print(f"Event log query exited {result.exited}: {result.stderr.strip() or '<no stderr>'}")
        return result.stdout

    u.check_startup_log(
        fetch_event_log,
        u.get_agent_version(
            remote_host,
            r'Set-Location "${Env:Programfiles}\Observe\observe-agent"; ./observe-agent version',
        ),
    )


def check_windows_config_heartbeat(remote_host: u.Host) -> None:
    """
    Check that the service sends its first config heartbeat, which happens right after the
    collector starts (OB-71336). The receiver's logs go to the Windows Event Log.
    """
    events_command = (
        '$svcPid = (Get-CimInstance Win32_Service -Filter "Name=\'ObserveAgent\'").ProcessId; '
        "$since = (Get-Process -Id $svcPid).StartTime; "
        'Get-WinEvent -FilterHashtable @{LogName="Application"; StartTime=$since} -ErrorAction SilentlyContinue '
        '| Where-Object { $_.ProviderName -eq "ObserveAgent" } '
        "| ForEach-Object { $_.Properties.Value }"
    )

    # The receiver logs these before "Sending config heartbeat" when it skips the heartbeat or
    # sends only part of it.
    failures = ("skipping heartbeat", "config was not provided", "failed to redact")

    messages = ""
    for _ in range(10):
        time.sleep(3)
        messages = remote_host.run_command(events_command).stdout
        if any(f in messages for f in failures):
            print(messages)
            u.die("❌ Observe Agent service skipped the config heartbeat or sent it incomplete")
        if "Sending config heartbeat" in messages:
            print("✅ Observe Agent service sent the config heartbeat")
            return
    print(messages)
    u.die("❌ No config heartbeat found in the Event Log")


@u.print_test_decorator
def run_test_docker(remote_host: u.Host, env_vars: dict) -> None:
    docker_prefix = u.get_docker_prefix(remote_host, detach=True)
    start_command = "start"

    # Start Observe Agent
    result = remote_host.run_command(docker_prefix + " " + start_command)
    if result.stderr:
        u.print_remote_result(result)
        u.die("❌ Error starting observe-agent container")
    else:
        print("✅ Observe Agent started successfully: " + result.stdout)

    # Get Observe Agent Container ID
    container_id = u.get_docker_container(remote_host)
    status_command = f"sudo docker exec {container_id} ./observe-agent status"

    # Check Agent Status
    agent_status = u.check_status_loop(remote_host, status_command)
    if not agent_status:
        result = remote_host.run_command_unsafe(f"sudo docker container logs {container_id}")
        u.print_remote_result(result)
        u.die("❌ Error in Observe Agent Status Test ")

    u.check_startup_log(
        lambda: remote_host.run_command(f"sudo docker logs {container_id} 2>&1").stdout,
        u.get_agent_version(
            remote_host, f"sudo docker exec {container_id} ./observe-agent version"
        ),
    )


@u.print_test_decorator
def run_test_linux(remote_host: u.Host, env_vars: dict) -> None:
    """
    Test to check if observe-agent is running correctly

    Args:
        remote_host (Host): instance to ssh into
        env_vars (dict): environment variables passed into for testing

    """

    # Restart rather than `enable --now`: an earlier test may have started the agent before
    # test_configure wrote its config, and the startup log guard needs this start's log.
    start_command = "sudo systemctl enable observe-agent && sudo systemctl restart observe-agent"
    status_command = "observe-agent status"

    # Start Observe Agent
    result = remote_host.run_command(start_command)
    u.print_remote_result(result)

    # Check Agent Status
    agent_status = u.check_status_loop(remote_host, status_command)
    if not agent_status:
        # If the agent never started up, try running start to see what the error is. Use unsafe because we expect a non-zero exit code.
        u.print_remote_result(
            remote_host.run_command_unsafe("timeout 10s sudo observe-agent start")
        )
        u.die("❌ Error in Observe Agent Status Test ")

    invocation = remote_host.run_command(
        "systemctl show --property InvocationID --value observe-agent"
    ).stdout.strip()
    u.check_startup_log(
        lambda: remote_host.run_command(
            f"sudo journalctl _SYSTEMD_INVOCATION_ID={invocation} --output cat --no-pager"
        ).stdout,
        u.get_agent_version(remote_host, "observe-agent version"),
    )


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
