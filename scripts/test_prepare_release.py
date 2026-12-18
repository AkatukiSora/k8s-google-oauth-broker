import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

from prepare_release import prepare_chart, release_metadata, verify_package


CHART = Path(__file__).resolve().parents[1] / "charts/k8s-google-oauth-broker"
TEST_DIGEST = "sha256:" + "0" * 64
IMAGE = "ghcr.io/akatukisora/k8s-google-oauth-broker"


class ReleaseMetadataTests(unittest.TestCase):
    def test_stable_release_includes_major_minor_patch_and_latest(self):
        self.assertEqual(
            release_metadata("v1.2.3"),
            {
                "version": "1.2.3",
                "image_version_tag": "v1.2.3",
                "image_tags": [
                    f"{IMAGE}:v1",
                    f"{IMAGE}:v1.2",
                    f"{IMAGE}:v1.2.3",
                    f"{IMAGE}:latest",
                ],
            },
        )

    def test_major_zero_remains_a_valid_tag(self):
        self.assertEqual(
            release_metadata("v0.1.0"),
            {
                "version": "0.1.0",
                "image_version_tag": "v0.1.0",
                "image_tags": [
                    f"{IMAGE}:v0",
                    f"{IMAGE}:v0.1",
                    f"{IMAGE}:v0.1.0",
                    f"{IMAGE}:latest",
                ],
            },
        )

    def test_prerelease_only_has_its_exact_image_tag(self):
        self.assertEqual(
            release_metadata("v1.2.3-rc.1"),
            {
                "version": "1.2.3-rc.1",
                "image_version_tag": "v1.2.3-rc.1",
                "image_tags": [f"{IMAGE}:v1.2.3-rc.1"],
            },
        )

    def test_build_metadata_is_preserved_in_chart_version_and_normalized_for_image(self):
        self.assertEqual(
            release_metadata("v1.2.3+build.1"),
            {
                "version": "1.2.3+build.1",
                "image_version_tag": "v1.2.3_build.1",
                "image_tags": [
                    f"{IMAGE}:v1",
                    f"{IMAGE}:v1.2",
                    f"{IMAGE}:v1.2.3_build.1",
                    f"{IMAGE}:latest",
                ],
            },
        )

    def test_rejects_non_semver_release_tags(self):
        for tag in ("latest", "v01.2.3", "v1.2", "v1.2.3+", "v1.2.3+build..1"):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                release_metadata(tag)

    def test_chart_copy_and_package_verification_keep_image_digest(self):
        with tempfile.TemporaryDirectory() as temporary_directory:
            temporary_path = Path(temporary_directory)
            chart_copy = temporary_path / "chart"
            prepare_chart(CHART, chart_copy, "v1.2.3-rc.1+build.1", TEST_DIGEST)

            chart_yaml = (chart_copy / "Chart.yaml").read_text(encoding="utf-8")
            values_yaml = (chart_copy / "values.yaml").read_text(encoding="utf-8")
            self.assertIn("version: 1.2.3-rc.1+build.1", chart_yaml)
            self.assertIn('appVersion: "1.2.3-rc.1+build.1"', chart_yaml)
            self.assertIn('  tag: "v1.2.3-rc.1_build.1"', values_yaml)
            self.assertIn(f'  digest: "{TEST_DIGEST}"', values_yaml)
            self.assertIn('  digest: ""', (CHART / "values.yaml").read_text(encoding="utf-8"))

            chart_copy.joinpath("Chart.yaml").write_text(
                chart_yaml.replace(
                    'appVersion: "1.2.3-rc.1+build.1"',
                    "appVersion: 1.2.3-rc.1+build.1",
                ),
                encoding="utf-8",
            )
            chart_copy.joinpath("values.yaml").write_text(
                values_yaml.replace(
                    '  tag: "v1.2.3-rc.1_build.1"',
                    "  tag: v1.2.3-rc.1_build.1",
                ).replace(
                    f'  digest: "{TEST_DIGEST}"',
                    f"  digest: {TEST_DIGEST}",
                ),
                encoding="utf-8",
            )
            self.assertIn(
                "appVersion: 1.2.3-rc.1+build.1",
                chart_copy.joinpath("Chart.yaml").read_text(encoding="utf-8"),
            )
            self.assertIn(
                "  tag: v1.2.3-rc.1_build.1",
                chart_copy.joinpath("values.yaml").read_text(encoding="utf-8"),
            )
            self.assertIn(
                f"  digest: {TEST_DIGEST}",
                chart_copy.joinpath("values.yaml").read_text(encoding="utf-8"),
            )

            package = temporary_path / "k8s-google-oauth-broker-1.2.3-rc.1+build.1.tgz"
            with tarfile.open(package, mode="w:gz") as archive:
                archive.add(chart_copy, arcname="k8s-google-oauth-broker")
            verify_package(package, "v1.2.3-rc.1+build.1", TEST_DIGEST)


class RenderedLabelTests(unittest.TestCase):
    def run_verifier(self, manifest: str, tag: str) -> subprocess.CompletedProcess[str]:
        with tempfile.TemporaryDirectory() as temporary_directory:
            rendered = Path(temporary_directory) / "rendered.yaml"
            rendered.write_text(manifest, encoding="utf-8")
            return subprocess.run(
                [
                    sys.executable,
                    str(Path(__file__).resolve().with_name("prepare_release.py")),
                    "verify-rendered-labels",
                    "--manifest",
                    str(rendered),
                    "--tag",
                    tag,
                ],
                capture_output=True,
                check=False,
                text=True,
            )

    def test_verifies_normalized_build_and_truncated_version_labels(self):
        for tag in ("v1.2.3+build.1", "v1.2.3+" + "a" * 70):
            version = tag[1:]
            label = version.replace("+", "_")[:63].rstrip("-._")
            with self.subTest(tag=tag):
                result = self.run_verifier(
                    f'''apiVersion: v1
kind: Service
metadata:
  labels:
    app.kubernetes.io/version: "{label}"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  labels:
    app.kubernetes.io/version: "{label}"
''',
                    tag,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("validated 2", result.stdout)

    def test_rejects_an_invalid_version_label_in_any_resource(self):
        result = self.run_verifier(
            '''apiVersion: v1
kind: Service
metadata:
  labels:
    app.kubernetes.io/version: "1.2.3_build.1"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  labels:
    app.kubernetes.io/version: "1.2.3+build.1"
''',
            "v1.2.3+build.1",
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("rendered metadata.labels contain invalid values", result.stderr)

    def test_rejects_invalid_metadata_label_values(self):
        result = self.run_verifier(
            '''apiVersion: v1
kind: Service
metadata:
  labels:
    helm.sh/chart: "k8s-google-oauth-broker-1.2.3_build.1."
    app.kubernetes.io/version: "1.2.3_build.1"
''',
            "v1.2.3+build.1",
        )
        self.assertNotEqual(result.returncode, 0)

    def test_rejects_invalid_pod_template_label_values(self):
        result = self.run_verifier(
            '''apiVersion: apps/v1
kind: Deployment
metadata:
  labels:
    app.kubernetes.io/version: "1.2.3_build.1"
spec:
  template:
    metadata:
      labels:
        rollout.example: "invalid_"
        app.kubernetes.io/version: "1.2.3_build.1"
''',
            "v1.2.3+build.1",
        )
        self.assertNotEqual(result.returncode, 0)


if __name__ == "__main__":
    unittest.main()
