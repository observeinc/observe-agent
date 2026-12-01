#!/usr/bin/env python3


import os
import sys
import re
import time
import utils as u


@u.print_test_decorator
def run_test_windows(remote_host: u.Host, env_vars: dict) -> None:
    """
    This test validates that the UserdataExecution.log finished successfully
    and ec2 instance is in stable state prior to running other


    Args:
        remote_host (Host): instance to ssh into
        env_vars (dict): environment variables passed into for testing

    Raises:
        RuntimeError: Failed to verify UserdataExecution.log or agent.logfile
    """

    tmp_file = "/tmp/UserdataExecution.log"
    cloud_init_file_timeout = 240  # 4 minutes

    if (
        "2022" in env_vars["machine_name"]
    ):  # Windows 2022 -  Test windows cloud-init file finished successfully
        print("Windows 2022 detected")
        cloud_init_file = r"/C:/ProgramData/Amazon/EC2Launch/log/agent.log"

        for _ in range(cloud_init_file_timeout):
            remote_host.get_file(
                cloud_init_file, tmp_file
            )  # This command will automatically test connection
            with open(tmp_file) as file:  # No encoding for windows 2022 needed
                content = file.read().lower()
                if "script execution finished successfully" in content:
                    print(" ✅ Verified agent.log had completed successfully!")
                    return
                else:
                    print(" Looking for the agent.log file to finish completing...")
            time.sleep(1)
        raise RuntimeError("❌ The agent.log file did not finish successfully in time")
    else:  # Windows 2016/2019 -   Test windows cloud-init file finished successfully
        print("Windows 2016 or 2019 detected")
        cloud_init_file = (
            r"/C:/ProgramData/Amazon/EC2-Windows/Launch/Log/UserdataExecution.log"
        )

        for _ in range(cloud_init_file_timeout):
            remote_host.get_file(
                cloud_init_file, tmp_file
            )  # This command will automatically test connection
            with open(tmp_file, encoding="utf-16") as file:
                content = file.read().lower()
                if "user data script completed" in content:
                    print(" ✅ Verified UserdataExecution had completed successfully!")
                    return
                else:
                    print(
                        " Looking for the UserdataExecution.log file to finish completing..."
                    )
            time.sleep(1)
        raise RuntimeError(
            "❌ The UserdataExecution file did not finish successfully in time"
        )


@u.print_test_decorator
def run_test_docker(remote_host: u.Host, env_vars: dict) -> None:
    # Since our test is being done on a linux EC2, we can just check it initializes and runs similar to linux test
    run_test_linux(remote_host, env_vars)

    # The user data installs Docker; wait until its daemon answers.
    for _ in range(36):
        result = remote_host.run_command_unsafe(
            "sudo docker info --format '{{.ServerVersion}}'"
        )
        if result.exited == 0:
            print(" ✅ Docker {} is running".format(result.stdout.strip()))
            return
        time.sleep(5)
    u.print_remote_result(
        remote_host.run_command_unsafe("sudo tail -n 50 /var/log/cloud-init-output.log")
    )
    raise RuntimeError("❌ Docker is not installed and running")


@u.print_test_decorator
def run_test_linux(remote_host: u.Host, env_vars: dict) -> None:
    """
    This test waits for cloud-init to finish and requires that it succeeded: a user data script
    that fails still ends cloud-init-output.log with "finished at".

    Args:
        remote_host (Host): instance to ssh into
        env_vars (dict): environment variables passed into for testing

    Raises:
        RuntimeError: cloud-init failed, or its status could not be read
    """
    result = None
    for _ in range(5):
        try:
            result = remote_host.run_command_unsafe(
                "sudo timeout 1200 cloud-init status --wait --long"
            )
            break
        except Exception as e:  # The SSH tunnel can drop during the wait.
            print(f"Retrying cloud-init status after: {e}")
            time.sleep(10)
    if result is None:
        raise RuntimeError("❌ Could not read the cloud-init status")
    u.print_remote_result(result)
    # cloud-init exits 1 when a module, such as the user data script, failed, and 2 (from 23.4)
    # on a recoverable error such as a deprecated config key; timeout exits 124.
    if result.exited not in (0, 2):
        u.print_remote_result(
            remote_host.run_command_unsafe("sudo tail -n 50 /var/log/cloud-init-output.log")
        )
        raise RuntimeError("❌ cloud-init did not succeed")
    print(" ✅ cloud-init succeeded")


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
