#!/usr/bin/env python3
import argparse
import sys
import base64
import binascii
from pathlib import Path
import urllib.parse
import client
from client import ApiError, emit, positive

MODELS = {"standard": "wan2.7-image", "professional": "wan2.7-image-pro"}

MAX_IMAGE_BYTES = 20 * 1024 * 1024
MIMES = {"image/jpeg", "image/jpg", "image/png", "image/bmp", "image/webp"}

def image_count(value):
    count = positive(value)
    if count > 4:
        raise argparse.ArgumentTypeError("Generate 1–4 images per request")
    return count

def boolean_value(value):
    if value not in ("true", "false"):
        raise argparse.ArgumentTypeError("Expected true or false")
    return value == "true"

def seed_value(value):
    seed = int(value)
    if not 0 <= seed <= 2147483647:
        raise argparse.ArgumentTypeError("seed must be between 0 and 2147483647")
    return seed

def image_mime(data):
    if data.startswith(b"\xff\xd8\xff"):
        return "image/jpeg"
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "image/png"
    if data.startswith(b"BM"):
        return "image/bmp"
    if data.startswith(b"RIFF") and data[8:12] == b"WEBP":
        return "image/webp"
    raise ApiError("Reference images must be JPEG, PNG, BMP or WEBP.")

def image_input(value):
    if not value or not value.strip():
        raise ApiError("Reference image cannot be empty.")
    if value.startswith("data:"):
        header, sep, encoded = value.partition(",")
        mime = header[5:].removesuffix(";base64")
        if not sep or not header.endswith(";base64") or mime not in MIMES:
            raise ApiError("Invalid reference image data URL.")
        if len(encoded) > ((MAX_IMAGE_BYTES + 2) // 3) * 4:
            raise ApiError("Each reference image must be at most 20 MB.")
        try:
            data = base64.b64decode(encoded, validate=True)
        except (ValueError, binascii.Error):
            raise ApiError("Invalid Base64 reference image.") from None
        detected = image_mime(data)
        if detected != ("image/jpeg" if mime == "image/jpg" else mime):
            raise ApiError("Reference image MIME type does not match its content.")
        if len(data) > MAX_IMAGE_BYTES:
            raise ApiError("Each reference image must be at most 20 MB.")
        return value
    if "://" in value:
        try:
            url = urllib.parse.urlsplit(value)
            if (url.scheme not in ("http", "https") or not url.hostname or url.username
                    or url.password or url.fragment or any(c.isspace() for c in value)):
                raise ValueError()
            url.port
        except ValueError:
            raise ApiError("Reference image must have a publicly accessible HTTP(S) URL.") from None
        return value
    try:
        with Path(value).expanduser().open("rb") as source:
            data = source.read(MAX_IMAGE_BYTES + 1)
    except OSError:
        raise ApiError("Cannot read local reference image. Check its path and permissions.") from None
    if len(data) > MAX_IMAGE_BYTES:
        raise ApiError("Each reference image must be at most 20 MB.")
    return "data:" + image_mime(data) + ";base64," + base64.b64encode(data).decode("ascii")

def generation_payload(args):
    payload = {"model": MODELS[args.tier], "prompt": args.prompt, "n": args.n}
    if args.image:
        if len(args.image) > 9:
            raise ApiError("Supply at most 9 reference images.")
        if len(args.prompt) > 5000:
            raise ApiError("Image editing instructions must be at most 5000 characters.")
        payload["image"] = [image_input(value) for value in args.image]
    options = ("size", "negative_prompt", "seed", "prompt_extend", "watermark")
    if not args.image and any(getattr(args, name) is not None for name in options if name != "size"):
        raise ApiError("These options require a reference image. Supply --image.")
    if args.size is not None:
        size = args.size
        allowed_sizes = ("1K", "2K", "4K") if args.tier == "professional" and not args.image else ("1K", "2K")
        if size not in allowed_sizes:
            raise ApiError("Supported sizes for this tier and input: " + ", ".join(allowed_sizes) + ". 4K requires professional text-to-image. Custom dimensions are unsupported. Confirm a supported size before submitting.")
    if args.negative_prompt is not None and not args.negative_prompt.strip():
        raise ApiError("Negative prompt cannot be empty.")
    for name in options:
        value = getattr(args, name)
        if value is not None:
            payload[name] = value
    return payload

def run(args):
    if args.command == "estimate":
        return client.estimate({"type": "image", "model": MODELS[args.tier], "n": args.count})
    client.check_generation(args)
    payload = generation_payload(args)
    result = client.request("POST", "/images/generations", payload)
    data = result.get("data")
    if not isinstance(data, list) or not data:
        raise ApiError("Image result missing. Verify the original response before submitting again.")
    images = [client.media_url(item) for item in data]
    emit({"status": "success", "images": images, **client.save_results("image", images, args.prompt, args.save_dir)})
    return 0

class DeprecatedEstimateN(argparse.Action):
    def __call__(self, parser, namespace, values, option_string=None):
        parser.error("Use --count for the total number of images to estimate at this tier. --n sets the number of images in a single generation request.")


def main():
    parser = argparse.ArgumentParser(description="Generate images", allow_abbrev=False)
    commands = parser.add_subparsers(dest="command", required=True)
    est = commands.add_parser("estimate", help="Estimate total credits for the selected tier and image count", allow_abbrev=False)
    gen = commands.add_parser("generate", help="Generate 1–4 images from one prompt, optionally with references", allow_abbrev=False)
    for command in (est, gen):
        command.add_argument("--tier", choices=tuple(MODELS), required=True)
    est.add_argument("--n", action=DeprecatedEstimateN, nargs="?", help=argparse.SUPPRESS)
    est.add_argument("--count", type=positive, default=1, help="Total images to estimate at this tier")
    gen.add_argument("--n", type=image_count, default=1, help="Images to generate for this prompt (1–4)")
    gen.add_argument("--prompt", "-p", required=True)
    gen.add_argument("--image", action="append", help="Reference image URL, Base64 data URL or local path; repeat up to 9 times")
    gen.add_argument("--size", help="Output size: 1K or 2K; professional text-only generation also supports 4K")
    gen.add_argument("--negative-prompt", help="Negative prompt")
    gen.add_argument("--seed", type=seed_value)
    for name in ("prompt-extend", "watermark"):
        gen.add_argument("--" + name, type=boolean_value,
                         metavar="true|false")
    gen.add_argument("--save-dir", default="media-results", help="Output directory (default: media-results/ in the working directory)")
    gen.add_argument("--confirmed", action="store_true")
    return client.execute(run, parser.parse_args())

if __name__ == "__main__":
    sys.exit(main())
