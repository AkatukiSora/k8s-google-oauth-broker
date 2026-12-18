#!/usr/bin/env python3
"""Derive release tags and inject a published image digest into a chart copy."""

from __future__ import annotations

import argparse
import json
import re
import shutil
import tarfile
from pathlib import Path


IMAGE = "ghcr.io/akatukisora/k8s-google-oauth-broker"
SEMVER_IDENTIFIER = r"(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
SEMVER_BUILD_IDENTIFIER = r"[0-9A-Za-z-]+"
LABEL_VALUE = re.compile(r"^(?:[A-Za-z0-9](?:[-_.A-Za-z0-9]{0,61}[A-Za-z0-9])?)?$")
APP_VERSION_LABEL = re.compile(r"(?m)^[ \t]*app\.kubernetes\.io/version:[ \t]*(?P<value>.*)$")
RELEASE_TAG = re.compile(
    rf"^v(?P<major>0|[1-9][0-9]*)\.(?P<minor>0|[1-9][0-9]*)\."
    rf"(?P<patch>0|[1-9][0-9]*)(?:-(?P<prerelease>{SEMVER_IDENTIFIER}"
    rf"(?:\.{SEMVER_IDENTIFIER})*))?(?:\+(?P<build>{SEMVER_BUILD_IDENTIFIER}"
    rf"(?:\.{SEMVER_BUILD_IDENTIFIER})*))?$"
)
IMAGE_DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")


def release_metadata(tag: str) -> dict[str, object]:
    match = RELEASE_TAG.fullmatch(tag)
    if match is None:
        raise ValueError(
            "release tag must be vMAJOR.MINOR.PATCH with optional SemVer prerelease/build metadata"
        )

    version = tag[1:]
    image_version_tag = tag.replace("+", "_")
    image_tags = [f"{IMAGE}:v{match['major']}"]
    if match["prerelease"] is None:
        image_tags.extend(
            [
                f"{IMAGE}:v{match['major']}.{match['minor']}",
                f"{IMAGE}:{image_version_tag}",
                f"{IMAGE}:latest",
            ]
        )
    else:
        image_tags = [f"{IMAGE}:{image_version_tag}"]

    return {
        "version": version,
        "image_version_tag": image_version_tag,
        "image_tags": image_tags,
    }


def _replace_once(path: Path, pattern: re.Pattern[str], replacement: str) -> None:
    content = path.read_text(encoding="utf-8")
    if len(list(pattern.finditer(content))) != 1:
        raise ValueError(f"expected one matching release field in {path}")
    path.write_text(pattern.sub(replacement, content, count=1), encoding="utf-8")


def prepare_chart(source: Path, destination: Path, tag: str, digest: str) -> None:
    metadata = release_metadata(tag)
    version = str(metadata["version"])
    image_version_tag = str(metadata["image_version_tag"])
    if not IMAGE_DIGEST.fullmatch(digest):
        raise ValueError("image digest must be sha256 followed by 64 lowercase hex digits")
    if destination.exists():
        raise ValueError(f"chart destination already exists: {destination}")

    destination.parent.mkdir(parents=True, exist_ok=True)
    shutil.copytree(source, destination)
    _replace_once(
        destination / "Chart.yaml",
        re.compile(r"(?m)^version: [^\r\n]+$"),
        f"version: {version}",
    )
    _replace_once(
        destination / "Chart.yaml",
        re.compile(r"(?m)^appVersion: [^\r\n]+$"),
        f"appVersion: {json.dumps(version)}",
    )
    _replace_once(
        destination / "values.yaml",
        re.compile(r"(?m)^  tag: [^\r\n]+$"),
        f"  tag: {json.dumps(image_version_tag)}",
    )
    _replace_once(
        destination / "values.yaml",
        re.compile(r'(?m)^  digest: ""$'),
        f"  digest: {json.dumps(digest)}",
    )


def _has_yaml_scalar(text: str, key: str, value: str, indent: int) -> bool:
    scalar = re.escape(value)
    prefix = re.escape(" " * indent + key)
    pattern = re.compile(rf"(?m)^{prefix}:[ \t]*(?:{scalar}|\"{scalar}\"|'{scalar}')[ \t]*$")
    return len(pattern.findall(text)) == 1


def verify_package(package: Path, tag: str, digest: str) -> None:
    metadata = release_metadata(tag)
    version = str(metadata["version"])
    image_version_tag = str(metadata["image_version_tag"])
    if not IMAGE_DIGEST.fullmatch(digest):
        raise ValueError("image digest must be sha256 followed by 64 lowercase hex digits")

    with tarfile.open(package, mode="r:gz") as archive:
        chart_files = {
            suffix: [member for member in archive.getmembers() if member.name.endswith(suffix)]
            for suffix in ("/Chart.yaml", "/values.yaml")
        }
        if any(len(members) != 1 for members in chart_files.values()):
            raise ValueError("package must contain exactly one Chart.yaml and values.yaml")
        chart = archive.extractfile(chart_files["/Chart.yaml"][0])
        values = archive.extractfile(chart_files["/values.yaml"][0])
        if chart is None or values is None:
            raise ValueError("package chart metadata could not be read")
        chart_text = chart.read().decode("utf-8")
        values_text = values.read().decode("utf-8")

    expected = (
        (chart_text, "version", version, 0),
        (chart_text, "appVersion", version, 0),
        (values_text, "tag", image_version_tag, 2),
        (values_text, "digest", digest, 2),
    )
    if any(not _has_yaml_scalar(*field) for field in expected):
        raise ValueError("packaged chart version, image tag, or image digest does not match release")


def verify_rendered_labels(manifest: Path, tag: str) -> int:
    version = str(release_metadata(tag)["version"])
    expected = version.replace("+", "_")[:63].rstrip("-._")
    matches = list(APP_VERSION_LABEL.finditer(manifest.read_text(encoding="utf-8")))
    labels = []
    for match in matches:
        value = match["value"].strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
            value = value[1:-1]
        labels.append(value)
    if not labels or any(
        value != expected or len(value) > 63 or LABEL_VALUE.fullmatch(value) is None
        for value in labels
    ):
        raise ValueError("rendered app.kubernetes.io/version labels are invalid")
    return len(labels)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)

    metadata_parser = commands.add_parser("metadata")
    metadata_parser.add_argument("tag")

    prepare_parser = commands.add_parser("prepare-chart")
    prepare_parser.add_argument("--source", type=Path, required=True)
    prepare_parser.add_argument("--destination", type=Path, required=True)
    prepare_parser.add_argument("--tag", required=True)
    prepare_parser.add_argument("--digest", required=True)

    verify_parser = commands.add_parser("verify-package")
    verify_parser.add_argument("--package", type=Path, required=True)
    verify_parser.add_argument("--tag", required=True)
    verify_parser.add_argument("--digest", required=True)

    labels_parser = commands.add_parser("verify-rendered-labels")
    labels_parser.add_argument("--manifest", type=Path, required=True)
    labels_parser.add_argument("--tag", required=True)

    args = parser.parse_args()
    if args.command == "metadata":
        metadata = release_metadata(args.tag)
        print(f"version={metadata['version']}")
        print("image_tags<<IMAGE_TAGS")
        print("\n".join(metadata["image_tags"]))
        print("IMAGE_TAGS")
    elif args.command == "prepare-chart":
        prepare_chart(args.source, args.destination, args.tag, args.digest)
    elif args.command == "verify-package":
        verify_package(args.package, args.tag, args.digest)
    else:
        count = verify_rendered_labels(args.manifest, args.tag)
        print(f"validated {count} rendered app.kubernetes.io/version labels")


if __name__ == "__main__":
    main()
