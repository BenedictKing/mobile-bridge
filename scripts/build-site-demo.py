#!/usr/bin/env python3
"""Build or verify the static product UI snapshot used by the offline demo."""

import argparse
import json
import re
import shutil
import subprocess
from pathlib import Path


def render_demo_index(source_web: Path) -> bytes:
    index = (source_web / "index.html").read_bytes().decode("utf-8")
    index = re.sub(r'<meta http-equiv="Content-Security-Policy"[^>]*>', "", index)
    csp = (
        "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "
        "img-src 'self' data: blob:; font-src 'self'; connect-src 'none'; "
        "form-action 'none'; base-uri 'none'; object-src 'none'"
    )
    index = index.replace(
        "<head>",
        '<head><meta http-equiv="Content-Security-Policy" content="' + csp + '">'
        '<script src="../../demo-data/isolation.js"></script>'
        '<script src="../../demo-data/accounts.js"></script>'
        '<script src="../../demo-data/web.js"></script>',
    )
    index = re.sub(r'(src|href)="/(?!/)', r'\1="./', index)
    index = index.replace('<link rel="manifest" href="./manifest.webmanifest">', "")

    # lazy.js loads assets by absolute path. Pages serves this preview below
    # /mobile-bridge/, so its manifest must contain paths relative to this page.
    lazy = (source_web / "lazy.js").read_text(encoding="utf-8")
    assets = {
        path: "." + path
        for path in sorted(set(re.findall(r"'(/[^']+)'", lazy)))
    }
    index = re.sub(
        r'(<script id="bridge-assets" type="application/json">).*?(</script>)',
        lambda match: match.group(1)
        + json.dumps(assets, ensure_ascii=False)
        + match.group(2),
        index,
    )
    index = index.replace(
        "</body>",
        '<script src="../../demo-data/scenes.js"></script></body>',
    )
    return index.encode("utf-8")


def expected_snapshot(source_web: Path) -> dict[Path, bytes]:
    # Read both required entries before publishing any snapshot files.
    index = Path("index.html")
    files = {index: render_demo_index(source_web)}
    for source_path in sorted(source_web.rglob("*")):
        if not source_path.is_file():
            continue
        relative_path = source_path.relative_to(source_web)
        if relative_path != index:
            files[relative_path] = source_path.read_bytes()
    return files


def check_snapshot(expected: dict[Path, bytes], output: Path) -> bool:
    actual = {}
    if output.is_dir():
        actual = {
            path.relative_to(output): path.read_bytes()
            for path in output.rglob("*")
            if path.is_file()
        }
    missing = sorted(expected.keys() - actual.keys())
    extra = sorted(actual.keys() - expected.keys())
    changed = sorted(
        path for path in expected.keys() & actual.keys()
        if expected[path] != actual[path]
    )
    if not (missing or extra or changed):
        print("Website demo snapshot matches web/")
        return True

    for path in missing:
        print(f"Missing generated file: {path}")
    for path in extra:
        print(f"Unexpected generated file: {path}")
    for path in changed:
        print(f"Stale generated file: {path}")
    return False


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--source", type=Path, default=Path("."))
    parser.add_argument(
        "--check",
        action="store_true",
        help="verify the checked-in snapshot without modifying it",
    )
    arguments = parser.parse_args()

    source = arguments.source.resolve()
    source_web = source / "web"
    site = Path(__file__).resolve().parents[1] / "site"
    output = site / "demo-product" / "web"
    if output.parent.name != "demo-product":
        raise SystemExit("unexpected demo target: " + str(output))

    try:
        expected = expected_snapshot(source_web)
    except (OSError, UnicodeError) as error:
        parser.exit(1, f"Cannot read demo source {source_web}: {error}\n")
    if arguments.check:
        return 0 if check_snapshot(expected, output) else 1

    revision = subprocess.check_output(
        ["git", "rev-parse", "--short", "HEAD"], cwd=source, text=True
    ).strip()
    if output.exists():
        shutil.rmtree(output)
    for relative_path, content in expected.items():
        destination = output / relative_path
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_bytes(content)

    print("Demo UI copied from", revision)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
