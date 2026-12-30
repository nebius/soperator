#!/usr/bin/env python3
"""Parse the /e2e PR comment in COMMENT_BODY into step outputs, or print the reply to post on the PR."""
from __future__ import annotations

import argparse
import os
import shlex
import sys
from typing import NoReturn

from e2e_pr_comment import inline_code


class CommandError(Exception):
    """The command is invalid; the message is the reply to the requester."""


class Parser(argparse.ArgumentParser):
    def error(self, message: str) -> NoReturn:
        raise ValueError(message)


def build_parser() -> Parser:
    parser = Parser(
        prog="/e2e",
        description="Run E2E tests against the Soperator build of this PR. Arguments can be combined in any order.",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        allow_abbrev=False,
        epilog="""\
examples:
  /e2e
  /e2e help
  /e2e --local --full
  /e2e my-terraform-branch --scenarios="features/internal_ssh.feature:3, features/observability.feature"
""",
    )
    parser.add_argument("terraform_ref", metavar="terraform-branch", nargs="?", default="main",
                        help="branch of the Terraform recipe repository (default: %(default)s)")
    parser.add_argument("--local", action="store_true",
                        help="use the E2E code from the PR branch (default: from main)")
    parser.add_argument("--full", action="store_true", help="also run scenarios tagged @heavy")
    parser.add_argument("--scenarios", metavar='"SELECTORS"', default="",
                        help="run only these feature files or scenarios, separated by commas, semicolons, or "
                             "whitespace; quotes are optional for lists without whitespace")
    return parser


def help_reply() -> str:
    return f"```text\n{build_parser().format_help().rstrip()}\n```"


def parse(comment: str) -> argparse.Namespace | None:
    """Return the parsed arguments, or None if the comment asks for help."""
    # A quoted newline in a value would add lines to GITHUB_OUTPUT.
    comment = " ".join(comment.split())
    command = comment.partition(" ")[0]
    if command == "/e2e-full":
        raise CommandError("Use `/e2e --full`.")
    try:
        if command != "/e2e":
            raise ValueError(f"unknown command: {command}")
        arguments = shlex.split(comment)[1:]
        # The help action of argparse exits on its own, without the code block that a PR comment needs.
        if {"help", "-h", "--help"}.intersection(arguments):
            return None
        return build_parser().parse_args(arguments)
    except ValueError as error:
        raise CommandError(f"Invalid command: {inline_code(error)}\n\n{help_reply()}") from error


def main() -> int:
    try:
        args = parse(os.environ["COMMENT_BODY"])
    except CommandError as error:
        print(error)
        return 1
    if args is None:
        print(help_reply())
        return 0
    with open(os.environ["GITHUB_OUTPUT"], "a") as out:
        out.write(
            "dispatch=true\n"
            f"terraform_ref={args.terraform_ref}\n"
            f"use_local={str(args.local).lower()}\n"
            f"run_heavy={str(args.full).lower()}\n"
            f"scenarios={args.scenarios}\n"
        )
    return 0


if __name__ == "__main__":
    sys.exit(main())
