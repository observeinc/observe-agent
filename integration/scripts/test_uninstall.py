#!/usr/bin/env python3
import utils as u
from test_install import _get_installation_package

STATUS_COMMAND = "observe-agent status"
CONFIG = "/etc/observe-agent/observe-agent.yaml"


def _remove_command(distribution: str) -> str:
    if "redhat" in distribution:
        return "sudo dnf remove -y observe-agent"
    return "sudo DEBIAN_FRONTEND=noninteractive dpkg -r observe-agent"


def _install_command(distribution: str, filename: str) -> str:
    if "redhat" in distribution:
        return f"cd ~ && sudo dnf install -y {filename}"
    return f"cd ~ && sudo dpkg -i {filename}"


def _require(remote_host: u.Host, command: str, want_exit: int, message: str) -> None:
    result = remote_host.run_command_unsafe(command)
    if result.exited != want_exit:
        u.die(f"❌ {message}: `{command}` exited {result.exited}\n{result.stdout}{result.stderr}")


@u.print_test_decorator
def run_test_linux(remote_host: u.Host, env_vars: dict) -> None:
    """
    Removes the package and checks that the service stops, is disabled and loses its binary
    while the config survives, then installs the package again and checks that the agent runs.
    """
    distribution = env_vars["machine_config"]["distribution"]
    filename, _ = _get_installation_package(env_vars)

    remote_host.run_command("sudo systemctl start observe-agent")
    if not u.check_status_loop(remote_host, STATUS_COMMAND):
        u.die("❌ Observe Agent is not running before the uninstall")

    u.print_remote_result(remote_host.run_command(_remove_command(distribution)))

    state = remote_host.run_command_unsafe("systemctl is-active observe-agent").stdout.strip()
    if state != "inactive":
        u.die(f"❌ The service is {state!r} after removal, not 'inactive'")
    _require(remote_host, "pgrep -x observe-agent", 1, "An observe-agent process outlived the removal")
    _require(remote_host, "systemctl is-enabled --quiet observe-agent", 1, "The service is still enabled")
    _require(remote_host, "test ! -e /usr/bin/observe-agent", 0, "The binary is still installed")
    # A removal keeps the user's config; rpm renames a modified one to .rpmsave.
    _require(
        remote_host,
        f"test -e {CONFIG} -o -e {CONFIG}.rpmsave",
        0,
        "The user's config is gone after removal",
    )
    print("✅ Removal stopped the service and kept the config")

    u.print_remote_result(remote_host.run_command(_install_command(distribution, filename)))
    # The package restores its default config over an rpm-saved one; put the user's back.
    remote_host.run_command(
        f"if [ -e {CONFIG}.rpmsave ]; then sudo cp {CONFIG}.rpmsave {CONFIG}; fi; "
        "sudo systemctl restart observe-agent"
    )
    if not u.check_status_loop(remote_host, STATUS_COMMAND, num_retries=15):
        u.die("❌ Observe Agent is not running after installing the package again")
    print("✅ A fresh install after removal starts the agent")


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

    distribution = env_vars["machine_config"]["distribution"]
    if "redhat" in distribution or "debian" in distribution:
        run_test_linux(remote_host, env_vars)
    else:
        # Windows installs from a zip and Docker runs an image: neither has a package to remove.
        print(f"Skipping: {distribution} has no package to remove")
