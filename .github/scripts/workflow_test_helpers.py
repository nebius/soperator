"""Helpers for tests that run the steps and evaluate the expressions of GitHub workflows."""
import json
from pathlib import Path
import re
import subprocess


WORKFLOWS = Path(__file__).resolve().parents[1] / "workflows"


def load(workflow):
    return json.loads(subprocess.check_output(["yq", "-o=json", ".", str(WORKFLOWS / workflow)], text=True))


def find_step(job, name):
    (found,) = [item for item in job["steps"] if item.get("name") == name]
    return found


def expression(text, **contexts):
    text = text.strip().removeprefix("${{").removesuffix("}}").replace("&&", " and ").replace("||", " or ")
    # GitHub allows hyphens in job names; Python needs getattr for them.
    text = re.sub(r"\bneeds\.([\w-]+)", r'getattr(needs, "\1")', text)
    # startsWith of GitHub ignores case.
    functions = {"always": lambda: True, "getattr": getattr,
                 "startsWith": lambda value, prefix: value.lower().startswith(prefix.lower())}
    return eval(" ".join(text.split()), {"__builtins__": {}, **functions}, contexts)
