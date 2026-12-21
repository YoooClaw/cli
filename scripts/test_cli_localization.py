"""Smoke-test the packaged CLI and bundled skills in a temporary profile."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


def verify(binary, root):
    def run(args, locale="en_US.UTF-8", zone="Asia/Shanghai", expected=0):
        env = {**os.environ, "YOOOCLAW_HOME": str(root), "YOOOCLAW_PROFILE": "default",
               "LC_ALL": locale, "LANG": locale, "TZ": zone}
        result = subprocess.run([binary, *args], capture_output=True, encoding="utf-8", env=env)
        if result.returncode != expected:
            raise AssertionError((args, result.returncode, result.stderr, result.stdout))
        return result.stdout

    pending = [()]
    count = 0
    while pending:
        command = pending.pop()
        args = [*command, "--help"]
        help_text = run(args)
        assert help_text == run(args, "zh_CN.UTF-8", "America/New_York"), command
        assert not re.search(r"[\u3400-\u9fff]", help_text.replace(str(root), "")), command
        count += 1
        listing = re.search(r"^Available Commands:\n(.*?)\n\n", help_text, re.M | re.S)
        if listing:
            for child in re.findall(r"^  (\S+)", listing[1], re.M):
                if child != "help":
                    pending.append((*command, child))

    checks = [
        (["voice", "list", "--last-days", "0"], "--last-days must be a positive integer"),
        (["share", "list", "--limit", "0"], "--limit must be positive and --offset cannot be negative"),
        (["knowledge", "query", " "], "Enter a question"),
    ]
    for lang, zone in [("en_US.UTF-8", "Asia/Shanghai"), ("zh_CN.UTF-8", "America/New_York")]:
        for args, message in checks:
            error = json.loads(run([*args, "--format", "json"], lang, zone, expected=1))["error"]
            assert error["code"] == "YOOOCLAW_INVALID_ARGUMENT", args
            assert error["message"] == message, args

    target = root / "skills"
    result = json.loads(run(["skills", "install", "--agent", "custom", "--target", str(target), "--format", "json"]))
    assert result["ok"]
    docs = list(target.glob("*/SKILL.md"))
    expected = {p.name for p in (Path(__file__).resolve().parents[1] / "skills").iterdir()
                if (p / "SKILL.md").is_file()}
    assert {doc.parent.name for doc in docs} == expected
    assert {"yoooclaw-knowledge", "yoooclaw-share"} <= expected
    for doc in docs:
        text = doc.read_text(encoding="utf-8")
        description = text.split("---", 2)[1]
        assert "Examples include" in description and re.search(r"[\u3400-\u9fff]", description), doc
        assert "yoooclaw language get --format json" in text, doc
        assert "## Output language" in text and "replyLanguage" in text, doc
    print(f"Verified {count} command help pages and {len(docs)} installed skills.")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        verify(str(Path(sys.argv[1]).resolve()), Path(directory))
