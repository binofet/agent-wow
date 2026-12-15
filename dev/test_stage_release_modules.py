"""Release module staging: every module folder gets a compose file pinned to its built image."""

from pathlib import Path
import shutil
import stat
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import stage_release_modules as stage  # noqa: E402

REPO = Path(__file__).resolve().parent.parent


class StageReleaseModulesTest(unittest.TestCase):
    def setUp(self):
        self.work = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.work)
        self.out = self.work / "out"

    def images(self):
        return {path.parent.name: f"sha256:{path.parent.name}" for path in (REPO / "modules").glob("*/module.yaml")}

    def test_every_repository_module_gets_a_pinned_compose(self):
        images = self.images()
        self.assertEqual(stage.main(["--source", str(REPO), "--out", str(self.out)]
                                    + [f"--image={name}={image}" for name, image in images.items()]), 0)
        for name, image in images.items():
            folder = self.out / name
            for file in ("module.yaml", "module.pb"):
                self.assertEqual((folder / file).read_bytes(), (REPO / "modules" / name / file).read_bytes())
            compose = yaml.safe_load((folder / "compose.yaml").read_text())
            source = yaml.safe_load((REPO / "modules" / name / "compose.yaml").read_text())
            for service, settings in compose["services"].items():
                self.assertNotIn("build", settings, name)
                self.assertEqual(settings["image"], image, name)
                expected = {key: value for key, value in source["services"][service].items() if key != "build"}
                self.assertEqual({key: value for key, value in settings.items() if key != "image"}, expected, name)

    def test_interpolation_is_left_to_the_operator(self):
        stage.stage(REPO, self.out, self.images())
        text = (self.out / "buddy-actions" / "compose.yaml").read_text()
        self.assertIn("${BUDDY_INDEPENDENT:-false}", text)
        self.assertIn("${BUDDY_NAV_DATA_DIR_HOST:-../../data/navigation}", text)

    def test_missing_or_unknown_images_are_refused(self):
        images = self.images()
        images.pop("buddy-quests")
        with self.assertRaisesRegex(stage.StageError, "no image for: buddy-quests"):
            stage.stage(REPO, self.out, images)
        images = self.images() | {"buddy-nothing": "sha256:x"}
        with self.assertRaisesRegex(stage.StageError, "buddy-nothing"):
            stage.stage(REPO, self.out, images)

    def test_a_folder_the_client_rejects_fails_the_stage(self):
        client = self.work / "agent-wow"
        client.write_text("#!/bin/sh\necho 'module buddy-actions: compose file: missing' >&2\nexit 1\n")
        client.chmod(client.stat().st_mode | stat.S_IEXEC)
        args = ["--source", str(REPO), "--out", str(self.out), "--agent-wow", str(client)]
        args += [f"--image={name}={image}" for name, image in self.images().items()]
        self.assertEqual(stage.main(args), 1)
        client.write_text("#!/bin/sh\necho '{}'\n")
        self.assertEqual(stage.main(args), 0)


if __name__ == "__main__":
    unittest.main()
