#!/usr/bin/env python3
import argparse
import sys
import client
from client import ApiError, emit
from image_generate import image_input
import time
import urllib.parse
from execution_guard import TaskState

MODEL = "wan3.0-video-prime"
DEFAULT_WAIT = 20 * 60
PENDING_STATUSES = ("PENDING", "RUNNING", "QUEUED")

def video_seconds(value):
    try:
        seconds = int(value)
    except (ValueError, TypeError):
        raise argparse.ArgumentTypeError("Video duration must be a whole number of seconds (2–30). Ask the user to choose and confirm a valid duration; do not round.") from None
    if not 2 <= seconds <= 30:
        raise argparse.ArgumentTypeError("Unsupported duration. Ask the user to choose and confirm 2–30 whole seconds.")
    return seconds

def video_input(args):
    image = getattr(args, "image_url", None)
    first = getattr(args, "first_frame_url", None)
    last = getattr(args, "last_frame_url", None)
    if image and (first or last):
        raise ApiError("Reference images and boundary frames are mutually exclusive.")
    if last and not first:
        raise ApiError("A last frame requires a first frame.")
    result = {"prompt": args.prompt}
    media = []
    for kind, value in (("reference_image", image), ("first_frame", first), ("last_frame", last)):
        if value is not None:
            media.append({"type": kind, "url": image_input(value)})
    if media:
        result["media"] = media
    return result


def task_result(task_id, output, result):
    status = str(output.get("task_status", "PENDING")).upper()
    item = {"task_id": task_id, "status": status}
    if result.get("request_id") is not None:
        item["request_id"] = client.diagnostic_text(result["request_id"], "")
    if status == "SUCCEEDED":
        item["video_url"] = client.media_url(output, "video_url")
    elif status not in PENDING_STATUSES:
        for field in ("code", "message"):
            if output.get(field) is not None:
                item[field] = client.diagnostic_text(output[field], "")
    return item


def emit_task(item, args):
    """输出任务状态；成功时附带本地保存结果与可直接粘贴的交付文本。"""
    state = getattr(args, "_task_state", None)
    if state:
        state.update(task_id=item.get("task_id"), status=item.get("status"))
    if item.get("video_url"):
        item.update(client.save_results("video", [item["video_url"]], getattr(args, "prompt", "") or "", args.save_dir))
    emit(item)


def query(task_id, args, timeout=60):
    result = client.request("GET", "/videos/tasks/" + urllib.parse.quote(task_id, safe=""), timeout=timeout)
    output = result.get("output")
    if not isinstance(output, dict) or not output.get("task_status"):
        raise ApiError("Task response missing output.task_status. Retain the task ID and verify the response contract.")
    item = task_result(task_id, output, result)
    emit_task(item, args)
    return item["status"]

def wait_seconds(value):
    seconds = int(value)
    if seconds < 0:
        raise argparse.ArgumentTypeError("Wait must be nonnegative. Use 0 for no polling.")
    return seconds


def wait_for_task(task_id, wait, args, initial_status="UNKNOWN"):
    deadline = time.monotonic() + wait
    status = initial_status
    while True:
        remaining = deadline - time.monotonic()
        if wait > 0 and remaining <= 0:
            emit({"task_id": task_id, "status": status, "wait_expired": True,
                  "message": "Polling window expired. Resume with the task ID instead of submitting another generation."})
            return 0
        try:
            status = query(task_id, args, timeout=min(60, remaining) if wait > 0 else 60)
        except ApiError as exc:
            exc.details.update(task_id=task_id, last_task_status=status)
            raise
        if status == "SUCCEEDED":
            return 0
        if status not in PENDING_STATUSES:
            return 1
        if wait == 0:
            return 0
        remaining = deadline - time.monotonic()
        if remaining > 0:
            time.sleep(min(10, remaining))


def run(args):
    if args.command == "estimate":
        return client.estimate({"type": "video", "model": MODEL, "resolution": args.resolution, "seconds": args.seconds})
    if args.command == "query":
        return wait_for_task(args.task_id, args.wait, args)
    client.check_generation(args)
    payload = {"model": MODEL, "input": video_input(args), "parameters": {"duration": args.seconds, "resolution": args.resolution}}
    result = client.request("POST", "/videos/generations", payload)
    output = result.get("output", {})
    task_id = output.get("task_id") if isinstance(output, dict) else None
    if not task_id:
        raise ApiError("Response missing task ID. Verify service records before submitting again.")
    item = task_result(task_id, output, result)
    status = item["status"]
    emit_task(item, args)
    if status not in PENDING_STATUSES:
        return 0 if status == "SUCCEEDED" else 1
    if args.wait == 0:
        return 0
    return wait_for_task(task_id, args.wait, args, status)

def build_parser():
    parser = argparse.ArgumentParser(description="Generate videos and query existing jobs")
    commands = parser.add_subparsers(dest="command", required=True)
    est = commands.add_parser("estimate", help="Estimate credits")
    gen = commands.add_parser("generate", help="Submit one video generation job")
    for command in (est, gen):
        command.add_argument("--seconds", type=video_seconds, required=True, help="Duration in whole seconds (2–30)")
        command.add_argument("--resolution", type=str.upper, choices=("480P", "720P", "1080P"), required=True)
    gen.add_argument("--prompt", "-p", required=True)
    gen.add_argument("--image", "--image-url", dest="image_url", help="Reference image HTTP(S) URL, Base64 data URL or local path")
    gen.add_argument("--first-frame", "--first-frame-url", dest="first_frame_url", help="First-frame URL, Base64 data URL or local path")
    gen.add_argument("--last-frame", "--last-frame-url", dest="last_frame_url", help="Last-frame URL, Base64 data URL or local path (requires first frame)")
    gen.add_argument("--confirmed", action="store_true")
    query_parser = commands.add_parser("query", help="Query an existing task")
    query_parser.add_argument("task_id")
    for command in (gen, query_parser):
        command.add_argument("--wait", type=wait_seconds, default=DEFAULT_WAIT,
                             help="Maximum polling seconds (default 1200). Use 0 to submit only or query once")
        command.add_argument("--save-dir", default="media-results", help="Output directory (default: media-results/ in the working directory)")
    return parser


def main():
    args = build_parser().parse_args()
    args._task_state = TaskState(args)
    exit_code = 1
    try:
        exit_code = client.execute(run, args)
        return exit_code
    finally:
        args._task_state.update(phase="ended", exit_code=exit_code)

if __name__ == "__main__":
    sys.exit(main())
