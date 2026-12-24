import dataclasses
import json
import os
import pathlib
import subprocess
import sys
import traceback
import typing


# Open the directory from which the checks should be run
def chdir_into_tmp() -> None:
    try:
        os.chdir("/tmp")
    except Exception as e:
        print(f"Failed to chdir into /tmp: {e}")
        sys.exit(0)


# TODO: Make it log raw health-checker JSON (multi-line is OK - same as in active checks)
def print_hc_result(
    res_desc: str,
    hc_exitcode: int = -1,
    hc_stdout: str = None,
    hc_stderr: str = None,
) -> None:
    print(res_desc)
    print(f"Health checker exit code: {hc_exitcode}")
    print("Health checker stdout:")
    print(hc_stdout)
    print("Health checker stderr:")
    print(hc_stderr)


@dataclasses.dataclass
class HealthCheckerResult:
    json: typing.Optional[dict] = None
    exitcode: int = -1
    stdout: str = ""
    stderr: str = ""
    final_status: str = ""
    first_failed_check: str = ""
    first_failed_error: str = ""


def get_hc_result(proc: subprocess.CompletedProcess) -> HealthCheckerResult:
    res = HealthCheckerResult()
    res.exitcode = proc.returncode
    res.stdout = proc.stdout
    res.stderr = proc.stderr

    try:
        valid_json = None
        for line in proc.stdout.splitlines():
            try:
                obj = json.loads(line)
            except json.decoder.JSONDecodeError:
                continue
            else:
                valid_json = obj

        res.json = valid_json
        res.final_status = res.json.get("status", "")

        for test in res.json.get("tests", []):
            test_name = test.get("name", "")
            for check in test.get("checks", []):
                check_name = check.get("name", "")
                check_state = check.get("state", {})
                if check_state.get("status", "") == "FAIL":
                    res.first_failed_check = f"{test_name}.{check_name}"
                    res.first_failed_error = check_state.get("error", "")
                    return res

        return res
    except Exception:
        return res


# Node-local marker that makes the health-checker report a failed check.
# It is written by acceptance tests to exercise node replacement without touching the
# host, and it never affects the health-checker runs of the platform itself.
INJECT_ERROR_MARKER = "/opt/soperator-outputs/local/health_checker_inject_error"
INJECT_ERROR_RESOLUTIONS = ("Unknown", "Redeploy", "RedeployProfile")


def inject_error_args(marker_path: str = INJECT_ERROR_MARKER) -> list[str]:
    try:
        with open(marker_path, encoding="utf-8") as marker:
            resolution = marker.read().strip()
    except FileNotFoundError:
        return []
    except OSError as e:
        print(f"Ignoring unreadable inject-error marker {marker_path}: {e}")
        return []
    if resolution not in INJECT_ERROR_RESOLUTIONS:
        print(f"Ignoring inject-error marker {marker_path} with unsupported resolution {resolution!r}")
        return []
    print(f"Injecting a failed health-checker check with resolution {resolution} because {marker_path} exists")
    return ["--inject-error", resolution]


def ensure_output_dir(path_str: str) -> None:
    path = pathlib.Path(path_str)

    old_umask = os.umask(0)
    try:
        path.mkdir(parents=True, exist_ok=True)
        os.chmod(path, 0o777)
    finally:
        os.umask(old_umask)


def health_checker_env() -> dict[str, str]:
    env = os.environ.copy()
    for run_level in ("R1", "R2", "R3"):
        env[f"HC_DCGMI_DIAG_{run_level}_DEBUGLOGFILE"] = "-"
        env[f"HC_DCGMI_DIAG_{run_level}_DEBUGLEVEL"] = "NONE"
    return env


try:
    # Get environment variables
    try:
        CHECKS_PLATFORM_TAG = os.environ["CHECKS_PLATFORM_TAG"]
        CHECKS_CONTEXT = os.environ["CHECKS_CONTEXT"]
    except KeyError as ke:
        print(f"Failed to get environment variable '{ke.args[0]}'")
        sys.exit(0)

    # Change into /tmp before running health-checker
    chdir_into_tmp()

    if CHECKS_CONTEXT not in ("prolog", "epilog", "hc_program"):
        print(f"Unknown context '{CHECKS_CONTEXT}'")
        sys.exit(0)

    # Set custom options for health-checker
    env = health_checker_env()

    output_dir = "/opt/soperator-outputs/local/health_checker_cmd_stdout"
    ensure_output_dir(output_dir)
    # Run Nebius GPU health-checker
    cmd = [
        "health-checker", "run",
        "-e", f"soperator_{CHECKS_CONTEXT}",
        "-p", CHECKS_PLATFORM_TAG,
        "-f", "json-partial",
        "--tests-stdout-path", output_dir,
        "--log-level", "info",
    ] + inject_error_args()
    proc = subprocess.run(
        cmd,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        universal_newlines=True,
        env=env,
    )
    result = get_hc_result(proc)
    # print(result)

    if result.exitcode == 0:
        if result.final_status == "PASS":
            print_hc_result(
                res_desc="All checks passed",
                hc_exitcode=result.exitcode,
                hc_stdout=result.stdout,
                hc_stderr=result.stderr,
            )
            sys.exit(0)
        elif result.final_status == "FAIL" and result.first_failed_check:
            print_hc_result(
                res_desc="Some checks failed",
                hc_exitcode=result.exitcode,
                hc_stdout=result.stdout,
                hc_stderr=result.stderr,
            )
            # Return details with the first failed check
            details = result.first_failed_check
            if result.first_failed_error:
                details = f"{result.first_failed_check}: {result.first_failed_error}"
            os.write(3, details.encode("utf-8", errors="backslashreplace"))
            sys.exit(1)
        elif result.final_status == "ERROR":
            print_hc_result(
                res_desc="Error when running checks",
                hc_exitcode=result.exitcode,
                hc_stdout=result.stdout,
                hc_stderr=result.stderr,
            )
            sys.exit(0)

    print_hc_result(
        res_desc="Unexpected result",
        hc_exitcode=result.exitcode,
        hc_stdout=result.stdout,
        hc_stderr=result.stderr,
    )
    sys.exit(0)

except Exception:
    print("Unhandled exception")
    traceback.print_exc()
    sys.exit(0)
