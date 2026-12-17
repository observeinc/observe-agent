from typing import Any, Callable, Dict, List, Tuple
from socket import error as socket_error
from collections import defaultdict

import json
import yaml
from fabric import Connection, Result
from paramiko.ssh_exception import (
    AuthenticationException,
    NoValidConnectionsError,
    SSHException,
)

import os
import re
import sys
import time

# The reviewed lines the agent may log at startup; TestStartupLogGuard applies the same file.
STARTUP_ALLOWLIST = os.path.join(
    os.path.dirname(os.path.abspath(__file__)),
    "..",
    "..",
    "observecol",
    "testdata",
    "startup_log_allowlist.yaml",
)
# The collector's last startup line, logged once every component has started.
READY_LINE = "Everything is ready. Begin running and processing data."
_CONSOLE_LEVEL = re.compile(r"^\d{4}-\d{2}-\d{2}T\S*\t(\w+)\t")
_MENTIONS_LEVEL = re.compile(r"\b(warn|warning|error|fatal|panic)\b", re.IGNORECASE)
_PROBLEM_LEVELS = {"warn", "error", "dpanic", "panic", "fatal"}
_VERSION_CORE = re.compile(r"(\d+)\.(\d+)\.(\d+)")


def die(message: str) -> None:
    print(message, file=sys.stderr)
    sys.exit(1)


def print_remote_result(result: Result) -> None:
    print(str(result))


def mask_credentials(env_vars: Dict[str, Any]) -> Dict[str, Any]:
    masked_env_vars = env_vars.copy()
    # Only mask if vars exist
    if (
        masked_env_vars["password"]
        and masked_env_vars["password"] is not None
        and masked_env_vars["password"] != "None"
    ):
        masked_env_vars["password"] = "*" * 5
    if (
        masked_env_vars["observe_token"]
        and masked_env_vars["observe_token"] is not None
        and masked_env_vars["observe_token"] != "None"
    ):
        masked_env_vars["observe_token"] = "*" * 5
    return masked_env_vars


def get_env_vars(need_observe: bool = False) -> Dict[str, Any]:
    """Gets environmental variables from OS and returns a dict of env_vars

    Args:
        need_observe (bool, optional): whether or not to require observe url/token variables.
          Defaults to False.

    Returns:
        _type_: dict of environment variables
    """
    host = os.environ.get("HOST")
    user = os.environ.get("USER")
    key_filename = os.environ.get("KEY_FILENAME")
    password = os.environ.get("PASSWORD")
    machine_name = os.environ.get("MACHINE_NAME")
    machine_config_string = os.environ.get("MACHINE_CONFIG")
    observe_url = os.environ.get("OBSERVE_URL")
    observe_token = os.environ.get("OBSERVE_TOKEN")

    mask = os.getenv("MASK", "True").lower() not in ("false", "0", "f", "no", "n")

    if host is None:
        die(
            "Error: HOST environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if user is None:
        die(
            "Error: USER environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if key_filename is None:
        die(
            "Error: KEY_FILENAME environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if (password == "None" or password is None) and "WINDOWS" in machine_name:
        die(
            "Error: Windows is specified but PASSWORD environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if machine_name is None:
        die(
            "Error: MACHINE_NAME environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if machine_config_string is None:
        die(
            "Error: MACHINE_CONFIG environment variable is not set. This should be an output variable from create_ec2 module"
        )

    if observe_url is None and need_observe:
        die(
            "Error: OBSERVE_URL environment variable is not set. This should be an output variable from setup_observe_variables module"
        )
    if observe_token is None and need_observe:
        die(
            "Error: OBSERVE_TOKEN environment variable is not set. This should be an output variable from setup_observe_variables module"
        )

    # Split the string into key-value pairs
    pairs = machine_config_string.split(",")
    data = {}
    for pair in pairs:
        key, value = pair.split(":", 1)  #
        data[key] = value

    env_vars = {
        "host": host,
        "user": user,
        "key_filename": key_filename,
        "password": password,
        "machine_name": machine_name,
        "machine_config": data,
        "observe_url": observe_url,
        "observe_token": observe_token,
    }

    # Mask sensitive vars before printing
    masked_env_vars = mask_credentials(env_vars)

    print("-" * 30)
    if mask:
        print("Masking Enabled")
        print("Env vars set to: \n", masked_env_vars)
    else:
        print("Masking Disabled")
        print("Env vars set to: \n", env_vars)
    print("-" * 30)

    return env_vars


def print_test_decorator(func):

    def wrapper(*args, **kwargs):
        print("*" * 30)
        print("Running Test:", func.__name__)
        result = func(*args, **kwargs)
        print("*" * 30)
        return result

    return wrapper


class ExampleException(Exception):  # We can put our custom exceptions here
    pass


class Host(object):
    """Host class for SSH into EC2 instances"""

    def __init__(self, host_ip, username, key_file_path, password=None):
        self.host_ip = host_ip
        self.username = username
        self.key_file_path = key_file_path
        self.password = password
        # Instances have no public IP; SSH is tunneled through an EC2 Instance Connect Endpoint.
        self.proxy_command = os.environ.get("SSH_PROXY_COMMAND")

    def _get_connection(self) -> Connection:
        connect_kwargs = {
            "key_filename": self.key_file_path,
            "password": self.password,
            "timeout": 60,
        }
        return Connection(
            host=self.host_ip,
            user=self.username,
            port=22,
            gateway=self.proxy_command,
            connect_kwargs=connect_kwargs,
        )

    def run_command(self, command) -> Result:
        result = self.run_command_unsafe(command)

        if result.failed:
            raise ExampleException(
                "The command `{0}` on host {1} failed with the error: "
                "{2}\n\nCommand output: {3}".format(
                    command,
                    self.host_ip,
                    str(result.stderr) or "<empty>",
                    str(result.stdout) or "<empty>",
                )
            )

        return result

    def run_command_unsafe(self, command) -> Result:
        try:
            with self._get_connection() as connection:
                print("Running `{0}` on {1}".format(command, self.host_ip))
                result = connection.run(command, warn=True, hide=True)
        except (socket_error, AuthenticationException) as exc:
            self._raise_authentication_err(exc)

        return result

    def put_file(self, local_path, remote_path) -> None:
        try:
            with self._get_connection() as connection:
                print(
                    "Copying {0} to {1} on host {2}".format(
                        local_path, remote_path, self.host_ip
                    )
                )
                connection.put(local_path, remote_path)
        except (socket_error, AuthenticationException) as exc:
            self._raise_authentication_err(exc)

    def get_file(self, remote_path, local_path) -> None:
        try:
            with self._get_connection() as connection:
                print(
                    "Copying {0} to {1} from host {2}".format(
                        remote_path, local_path, self.host_ip
                    )
                )
                connection.get(remote_path, local_path)
        except (socket_error, AuthenticationException) as exc:
            self._raise_authentication_err(exc)

    def _raise_authentication_err(self, exc) -> None:
        raise ExampleException(
            "SSH: could not connect to {host} "
            "(username: {user}, key: {key}): {exc}".format(
                host=self.host_ip, user=self.username, key=self.key_file_path, exc=exc
            )
        )

    def test_conection(self, timeout=60) -> None:
        """Tests SSH connection to the host

        Args:
            timeout (int, optional): how long to wait for the connection to be established. Defaults to 60.

        Raises:
            RuntimeError: SSH connection failures if the timeout is reached and no valid connection found
        """
        print(
            "Testing SSH connection to host {} with timeout {}s".format(
                self.host_ip, timeout
            )
        )
        for _ in range(timeout):
            connection = self._get_connection()
            try:
                connection.open()
                print("✅ SSH connection successful")
                connection.close()
                return
            # SSHException covers the tunnel closing before sshd is up.
            except (socket_error, NoValidConnectionsError, SSHException) as exc:
                print(f"❌ SSH connection failed: {exc}")
            time.sleep(1)
        raise RuntimeError(" ❌ The SSH connection failed")


def check_status_loop(
    remote_host: "Host",
    status_command: str,
    num_retries: int = 10,
    sleep_seconds: float = 1.5,
) -> bool:
    """Run Check Status Command in a loop to wait for observe-agent to start

    Args:
        remote_host (Host): instance to ssh into
        status_command (str): windows/linux status command to run
        num_retries (int): number of times to check for the running agent before giving up
        sleep_seconds (float): number of seconds to sleep between each retry

    Returns:
        bool: agent_status
    """
    agent_status = False
    time.sleep(sleep_seconds)
    for _ in range(num_retries):
        metrics_dict = defaultdict(list)
        try:
            result = remote_host.run_command(status_command)
        except Exception as e:
            print("Ignoring exception: ", e)
            time.sleep(sleep_seconds)
            continue
        for line in result.stdout.splitlines():
            if ":" in line:
                metric, value = line.split(":", 1)
                metric = metric.strip()
                value = value.strip()
                metrics_dict[metric].append(value)
            print(line)
        if metrics_dict["Status"] and metrics_dict["Status"][0] == "Running":
            print("✅ Observe Agent is active and running without errors!")
            agent_status = True
            break
        print(
            "❌ Observe Agent is not running. Retry Count is {}/{}...".format(
                _ + 1, num_retries
            )
        )
        time.sleep(sleep_seconds)
    return agent_status


def get_agent_version(remote_host: Host, version_command: str) -> str:
    """Get the current version of the observe-agent

    Args:
        remote_host (Host): instance to ssh into
        version_command (str): command to get version

    Returns:
        str: version string
    """
    try:
        result = remote_host.run_command(version_command)
        if result.exited == 0:
            # Extract version from output - format is "observe-agent version: X.Y.Z" or "observe-agent version X.Y.Z"
            version_line = result.stdout.strip()
            version_match = re.search(r"version:?\s+(\S+)", version_line)
            if version_match:
                return version_match.group(1)
        return "unknown"
    except Exception as e:
        print(f"Error getting version: {e}")
        return "unknown"


def get_docker_image(remote_host: Host) -> str:
    result = remote_host.run_command(
        'sudo docker images --format "{{.Repository}}:{{.Tag}}"'
    )
    images = [line.strip() for line in result.stdout.splitlines() if "SNAPSHOT" in line]
    if len(images) != 1:
        die("❌ Error in finding observe-agent image\n" + str(result))

    return images[0]


def get_docker_prefix(
    remote_host: Host,
    detach: bool = False,
    mount_config: bool = True,
    extra_args: str = "",
) -> str:
    image = get_docker_image(remote_host)
    return f'sudo docker run {"-d --restart on-failure" if detach else ""} \
        --mount type=bind,source=/proc,target=/hostfs/proc,readonly \
        --mount type=bind,source=/snap,target=/hostfs/snap,readonly \
        --mount type=bind,source=/boot,target=/hostfs/boot,readonly \
        --mount type=bind,source=/var/lib,target=/hostfs/var/lib,readonly \
        --mount type=bind,source=/var/log,target=/hostfs/var/log,readonly \
        --mount type=bind,source=/var/lib/docker/containers,target=/var/lib/docker/containers,readonly \
        {"--mount type=bind,source=$(pwd)/observe-agent.yaml,target=/etc/observe-agent/observe-agent.yaml" if mount_config else ""} \
        {extra_args} \
        --pid host {image}'


def upload_default_docker_config(env_vars: dict, remote_host: Host) -> None:
    home_dir = "/home/{}".format(env_vars["user"])
    # Upload default observe-agent.yaml to remote host home dir
    # mount via $(pwd)/observe-agent.yaml,target=/etc/observe-agent/observe-agent.yaml
    observe_agent_file_path = os.path.abspath(
        os.path.join(os.getcwd(), "..", "packaging/linux/config/observe-agent.yaml")
    )
    print(f"Path to 'observe-agent.yaml' file: {observe_agent_file_path }")
    remote_host.put_file(local_path=observe_agent_file_path, remote_path=home_dir)


def get_docker_container(remote_host: Host) -> str:
    get_container_command = 'sudo docker ps --filter "status=running" --format "{{.ID}} {{.Image}} {{.CreatedAt}}"'
    result = remote_host.run_command(get_container_command)
    running = [
        line.strip() for line in result.stdout.splitlines() if "SNAPSHOT" in line
    ]
    if len(running) == 0:
        # No container matched our filter. Get logs from all containers to help debug.
        result = remote_host.run_command('sudo docker ps --format "{{.ID}}"')
        if result.stdout != "":
            container_ids = result.stdout.splitlines()
            for container_id in container_ids:
                print(
                    "Logs for container {}:".format(container_id),
                    file=sys.stderr,
                )
                result = remote_host.run_command(
                    "sudo docker logs {}".format(container_id)
                )
                print_remote_result(result)
        else:
            print_remote_result(result)
        die(
            "❌ Error in finding observe-agent container; command output:\n{}\ncommand error:\n{}".format(
                result.stdout or "<empty>",
                result.stderr or "<empty>",
            )
        )
        return ""
    if len(running) > 1:
        die(
            "❌ Error in finding observe-agent container, too many snapshots running:\n"
            + result.stdout
        )
    # Only one snapshot running; return the ID from the first line.
    return running[0].split()[0]


def parse_version(version: str) -> Tuple[int, int, int]:
    """Returns the major, minor and patch numbers of a version such as v2.19.2 or
    2.19.2-SNAPSHOT-abc123."""
    match = _VERSION_CORE.search(version)
    if not match:
        raise ValueError(f"{version!r} is not a version")
    return tuple(int(n) for n in match.groups())


def load_startup_allowlist(path: str = STARTUP_ALLOWLIST) -> List[dict]:
    with open(path) as f:
        entries = yaml.safe_load(f)["allowlist"]
    for entry in entries:
        if not entry.get("pattern") or not str(entry.get("reason", "")).strip():
            raise ValueError(f"allowlist entry {entry} needs a pattern and a reason")
        entry["re"] = re.compile(entry["pattern"])
        if entry.get("until"):
            parse_version(str(entry["until"]))
    return entries


def is_problem_line(line: str) -> bool:
    """Whether a log line is a warning or worse. A line without a level, such as a plain
    stderr print, counts when it mentions one; an indented line continues a stack trace."""
    match = _CONSOLE_LEVEL.match(line)
    if match:
        return match.group(1).lower() in _PROBLEM_LEVELS
    try:
        entry = json.loads(line)
    except ValueError:
        entry = None
    if isinstance(entry, dict) and entry.get("level"):
        return str(entry["level"]).lower() in _PROBLEM_LEVELS
    return not line.startswith(("\t", " ")) and bool(_MENTIONS_LEVEL.search(line))


def startup_lines(log: str) -> Tuple[List[str], bool]:
    """Returns the lines up to and including the ready line, and whether it was found."""
    lines = log.replace("\r\n", "\n").split("\n")
    for i, line in enumerate(lines):
        if READY_LINE in line:
            return lines[: i + 1], True
    return lines, False


def check_startup_lines(lines: List[str], allowlist: List[dict], version: str) -> List[str]:
    """Returns each problem line that no entry allows, and each entry whose until the version
    under development has reached: the next minor release after version, so an entry fails
    while its release is prepared rather than after it ships."""
    problems = []
    major, minor, _ = parse_version(version)
    developing = (major, minor + 1, 0)
    for entry in allowlist:
        until = entry.get("until")
        if until and developing >= parse_version(str(until)):
            problems.append(
                f"allowlist entry {entry['pattern']!r} expires at {until}, and the next release "
                f"after {version} is {major}.{minor + 1}.0: fix the cause and remove the entry"
            )
    for line in lines:
        if is_problem_line(line) and not any(e["re"].search(line) for e in allowlist):
            problems.append("unexpected startup line: " + line)
    return problems


def check_startup_log(fetch_log: Callable[[], str], version: str) -> None:
    """Fetches the log of the agent's latest start until it holds the ready line, then dies
    on each warning or error before it that the startup allowlist does not cover."""
    try:
        parse_version(version)
    except ValueError:
        die(f"❌ Could not read the agent version for the startup log guard: {version}")
    log = ""
    for _ in range(10):
        log = fetch_log()
        lines, ready = startup_lines(log)
        if ready:
            break
        time.sleep(3)
    else:
        die(f"❌ The log of this agent start has no {READY_LINE!r} line:\n{log}")
    problems = check_startup_lines(lines, load_startup_allowlist(), version)
    if problems:
        die(
            "❌ Startup log guard: fix the cause, or add a reviewed entry (pattern, reason, "
            "until) to observecol/testdata/startup_log_allowlist.yaml\n" + "\n".join(problems)
        )
    print(f"✅ No unexpected warnings or errors in {len(lines)} startup log lines")
