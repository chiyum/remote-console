#!/usr/bin/env python3
"""隔離測試簽章發行契約。出具合成證據，所有系統服務指令使用替身。"""

import hashlib
import json
import os
import plistlib
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

TEAM = "MOCKTEAM01"
IDENTIFIER = "com.chiyum.remote-console"
FINGERPRINT = "AB" * 20
LABEL = "com.example.fixture.dev-console.web"
REPO = Path(__file__).resolve().parents[1]


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def write_image(path, body, **changes):
    image = {"body": body, "kind": "official", "team": TEAM, "identifier": IDENTIFIER, "runtime": True,
             "timestamp": True, "dr": "stable-v1"}
    image.update(changes)
    path.write_text(json.dumps(image, sort_keys=True))


def mock_codesign(args):
    path = Path(args[-1])
    image = json.loads(path.read_text())
    if "--sign" in args:
        assert args == ["--force", "--sign", FINGERPRINT, "--identifier", IDENTIFIER, "--options", "runtime",
                        "--timestamp", "--", str(path)]
        with open(os.environ["MOCK_SIGN_LOG"], "a") as stream:
            stream.write("sign\n")
        write_image(path, image["body"])
        return 0
    if "--verify" in args:
        assert "--all-architectures" in args and "--strict" in args
        if path.name.startswith(".dc-install.") and os.environ.get("MOCK_REJECT_TEMP") == "1":
            return 1
        if image.get("kind") not in {"official", "adhoc"} or image.get("damaged"):
            return 1
        requirement = next((item[3:] for item in args if item.startswith("-R=")), "")
        if not requirement:
            return 0
        if requirement.startswith("mockdr:"):
            return int(requirement[7:] not in image.get("accepts", [image.get("dr")]))
        trusted = (f'anchor apple generic and identifier "{IDENTIFIER}" and certificate '
                   '1[field.1.2.840.113635.100.6.2.6] exists and certificate '
                   f'leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "{TEAM}"')
        return int(requirement != trusted or image["kind"] != "official" or image["team"] != TEAM
                   or image["identifier"] != IDENTIFIER)
    if "-r-" in args:
        print("designated => mockdr:" + image["dr"])
        return 0
    if os.environ.get("MOCK_UNKNOWN_SIGNING_DETAILS") == "1":
        print(f"{path}: internal signing error", file=sys.stderr)
        return 1
    if image.get("kind") == "unsigned":
        print(f"{path}: code object is not signed at all", file=sys.stderr)
        return 1
    if image.get("kind") == "adhoc":
        print("Identifier=a.out")
        print("Signature=adhoc")
        return 0
    print("Identifier=" + image["identifier"])
    print("TeamIdentifier=" + image["team"])
    print(f'Authority=Developer ID Application: Fixture ({image["team"]})')
    flag = "0x10000(runtime)" if image["runtime"] else "0x0(none)"
    print("CodeDirectory v=20500 size=120 flags=" + flag)
    print("CDHash=" + sha(path)[:40])
    if image["timestamp"]:
        print("Timestamp=synthetic")
    return 0


def mock_tool(name, args):
    if name == "codesign":
        return mock_codesign(args)
    if name == "lipo":
        assert args[0] == "-archs"
        print(os.uname().machine)
        return 0
    if name == "payload":
        body = json.loads(Path(args[0]).read_text())["body"]
        Path(args[1]).write_text(body)
        print(sha(Path(args[1])))
        return 0
    if name == "security":
        assert args == ["find-identity", "-v", "-p", "codesigning"]
        if os.environ.get("MOCK_IDENTITY") == "missing":
            print("0 valid identities found")
        else:
            print(f'  1) {FINGERPRINT} "Developer ID Application: Fixture ({TEAM})"')
        return 0
    if name == "dscl":
        print("NFSHomeDirectory:", os.environ["MOCK_LOGIN_HOME"])
        return 0
    if name == "go":
        if os.environ.get("MOCK_HOLD_BUILD"):
            signal = Path(os.environ["MOCK_HOLD_BUILD"])
            signal.touch()
            while not signal.with_suffix(".stop").exists():
                time.sleep(0.05)
            return 95
        if args == ["version"]:
            print("go version mock darwin/arm64")
        else:
            path = Path(args[args.index("-o") + 1])
            write_image(path, os.environ.get("MOCK_GO_BODY", "A"), kind="unsigned")
        return 0
    if name in {"launchctl", "lsof"}:
        with open(os.environ["MOCK_READ_LOG"], "a") as stream:
            stream.write(name + " " + " ".join(args) + "\n")
        if name == "lsof":
            if os.environ.get("MOCK_SOCKET") == "active":
                print("p4321")
                return 0
            if os.environ.get("MOCK_SOCKET") == "unknown":
                print("Could not inspect sockets", file=sys.stderr)
            return 1
        assert args[0] == "print"
        if len(args[1].split("/")) == 2 or os.environ.get("MOCK_WEB") == "loaded":
            return 0
        if os.environ.get("MOCK_WEB") == "unknown":
            print("Unable to inspect domain", file=sys.stderr)
        else:
            print(f'Could not find service "{LABEL}" in domain for user gui: {os.getuid()}', file=sys.stderr)
        return 113
    with open(os.environ["MOCK_MUTATION_LOG"], "a") as stream:
        stream.write(name + "\n")
    return 97


class ArtifactTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="dev-console-artifact-")
        self.addCleanup(scratch.cleanup)
        self.work = Path(scratch.name).resolve()
        self.repo = self.work / "checkout"
        self.tools = self.work / "tools"
        self.protected = self.work / "login-home"
        self.isolated = self.work / "isolated-home"
        for path in (self.repo / "scripts", self.tools, self.protected, self.isolated):
            path.mkdir(parents=True)
        for path in ("install.sh", "scripts/artifact.sh", "scripts/artifact-lib.sh",
                     "scripts/ttyd-attach.sh", "scripts/ttyd-run.sh", "scripts/merge-hooks.sh"):
            shutil.copy2(REPO / path, self.repo / path)
        names = ("codesign", "lipo", "payload", "security", "dscl", "go", "launchctl", "lsof",
                 "brew", "ttyd", "tmux", "tailscale", "hook-writes")
        for name in names:
            program = self.tools / name
            program.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{Path(__file__).resolve()}" --mock {name} "$@"\n')
            program.chmod(0o700)
        shutil.copyfile(self.tools / "hook-writes", self.repo / "scripts/merge-hooks.sh")
        for path in (self.repo / "scripts/artifact-lib.sh", self.repo / "scripts/artifact.sh"):
            body = path.read_text()
            for executable, name in (("/usr/bin/codesign", "codesign"), ("/usr/bin/lipo", "lipo"),
                                     ("/usr/bin/security", "security"), ("/usr/bin/dscl", "dscl"),
                                     ("/bin/launchctl", "launchctl"), ("/usr/sbin/lsof", "lsof")):
                body = body.replace(executable, str(self.tools / name))
            if path.name == "artifact.sh":
                body = body.replace("release_payload_sha ", f'"{self.tools / "payload"}" ')
            path.write_text(body)
        jq_dir = Path(shutil.which("jq")).parent
        self.env = {"HOME": str(self.isolated), "MOCK_LOGIN_HOME": str(self.protected),
                    "PATH": f"{self.tools}:{jq_dir}:/usr/bin:/bin:/usr/sbin:/sbin",
                    "DC_LABEL_PREFIX": "com.example.fixture", "DC_ALLOWED_LOGINS": "fixture@example.com",
                    "DC_TAILNET": "fixture-tailnet", "DC_TS_HOSTNAME": "fixture",
                    "MOCK_SIGN_LOG": str(self.work / "sign.calls"), "MOCK_READ_LOG": str(self.work / "read.calls"),
                    "MOCK_MUTATION_LOG": str(self.work / "mutation.calls")}
        self.addCleanup(lambda: self.assertFalse((self.work / "mutation.calls").exists()))

    def run_command(self, script, *args, home=None, error=None, **env):
        chosen = home if home is not None else self.isolated
        result = subprocess.run([str(self.repo / script), *map(str, args)], text=True, capture_output=True,
                                env={**self.env, "TARGET_HOME": str(chosen), **env}, timeout=20)
        if error is None:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn(error, result.stderr)
        return result.stdout

    def artifact(self, *args, **kwargs):
        return self.run_command("scripts/artifact.sh", *args, **kwargs)

    @staticmethod
    def prefix(home):
        return home / ".local/share/dev-console"

    def staged(self, fixture, **kwargs):
        digest = sha(fixture)
        self.artifact("stage", fixture, digest, **kwargs)
        return digest

    def test_signed_install_and_fail_closed_candidates(self):
        self.artifact("configure", TEAM, "verifier")
        policy = self.prefix(self.isolated) / "signing-policy"
        before = policy.read_bytes()
        image = self.work / "valid"
        write_image(image, "A")
        quarantine = "0083;00000000;Fixture;"
        subprocess.run(["/usr/bin/xattr", "-w", "com.apple.quarantine", quarantine, str(image)], check=True)
        digest = sha(image)
        binary = self.prefix(self.isolated) / "bin/dev-console"
        settings = {"DC_SIGNED_ARTIFACT": str(image), "DC_SIGNED_ARTIFACT_SHA256": digest}
        self.run_command("install.sh", error="請提供 DC_SIGNED_ARTIFACT")
        self.run_command("install.sh", NO_LOAD="0", **settings)
        self.assertEqual(sha(binary), digest)
        installed_quarantine = subprocess.check_output(
            ["/usr/bin/xattr", "-p", "com.apple.quarantine", str(binary)], text=True
        )
        # macOS 可能重寫來源/時間格式，確認兩次複製後 quarantine 仍存在。
        self.assertRegex(installed_quarantine, r"^[0-9a-f]{4};")
        inode = binary.stat().st_ino
        self.run_command("install.sh", NO_LOAD="1", **settings)
        self.assertEqual(binary.stat().st_ino, inode)
        for changes in ({"kind": "unsigned"}, {"kind": "adhoc"}, {"identifier": "invalid"},
                        {"team": "OTHERTEAM1"}, {"damaged": True}, {"timestamp": False}, {"runtime": False}):
            with self.subTest(changes=changes):
                write_image(image, "B", **changes)
                signed = {"DC_SIGNED_ARTIFACT": str(image), "DC_SIGNED_ARTIFACT_SHA256": sha(image)}
                self.run_command("install.sh", error="成品摘要或簽章不符", **signed)
                self.artifact("stage", image, sha(image), error="成品摘要或簽章不符")
                self.assertEqual(sha(binary), digest)
                self.assertEqual(binary.stat().st_ino, inode)
        self.artifact("build", self.work / "output", FINGERPRINT, error="本主機是驗證端")
        self.assertEqual(policy.read_bytes(), before)
        policy.chmod(0o644)
        self.run_command("install.sh", error="0600")
        policy.unlink()
        self.run_command("install.sh", error="請先恢復本機簽章政策")
        self.run_command("install.sh", MOCK_UNKNOWN_SIGNING_DETAILS="1", error="無法確認現用成品的簽章")
        self.assertEqual(binary.stat().st_ino, inode)
        self.assertFalse((self.isolated / ".claude").exists())

    def test_migration_upgrade_and_restore(self):
        self.artifact("configure", TEAM, "verifier")
        prefix = self.prefix(self.isolated)
        binary = prefix / "bin/dev-console"
        binary.parent.mkdir()
        write_image(binary, "legacy", kind="adhoc")
        old = sha(binary)
        path_a = self.work / "A"
        path_b = self.work / "B"
        write_image(path_a, "A")
        write_image(path_b, "B")
        a = self.staged(path_a)
        b = self.staged(path_b)
        self.artifact("check", a, old, error="初次 ad-hoc")
        self.artifact("check", a, b, "--migrate-adhoc", error="基準不符")
        self.artifact("check", a, old, "--migrate-adhoc")
        self.assertEqual(sha(binary), old)
        self.artifact("apply", a, old, "--offline", "--migrate-adhoc")
        self.assertEqual(sha(prefix / f"releases/adhoc-{old}/dev-console"), old)
        self.assertEqual(sha(binary), a)
        self.artifact("check", b, a, "--migrate-adhoc", error="ad-hoc")
        self.artifact("apply", b, a, error="--offline")
        self.artifact("apply", b, a, "--offline", MOCK_REJECT_TEMP="1", error="未能安全驗證")
        self.assertEqual(sha(binary), a)
        self.assertEqual(list(binary.parent.glob(".dc-install.*")), [])
        self.artifact("apply", b, a, "--offline")
        self.assertEqual(sha(binary), b)
        self.artifact("restore", a, b, "--offline")
        self.assertEqual(sha(binary), a)
        write_image(path_b, "other-DR", dr="stable-v2", accepts=["stable-v1", "stable-v2"])
        incompatible = self.staged(path_b)
        self.artifact("apply", incompatible, a, "--offline", error="雙向")
        self.assertEqual(sha(binary), a)
        self.artifact("restore", old, a, "--offline", error="暫存成品")

    def test_build_cache_revalidates_and_does_not_write_live_binary(self):
        self.artifact("configure", TEAM, "signer")
        a = self.work / "A"
        b = self.work / "B"
        c = self.work / "C"
        self.artifact("build", a, FINGERPRINT, MOCK_IDENTITY="missing", error="沒有指定 Team")
        self.artifact("build", a, FINGERPRINT)
        inode = a.stat().st_ino
        self.assertIn("重用", self.artifact("build", a, FINGERPRINT, MOCK_IDENTITY="missing"))
        self.assertEqual(a.stat().st_ino, inode)
        self.assertIn("重用", self.artifact("build", b, FINGERPRINT, MOCK_IDENTITY="missing"))
        self.assertEqual(sha(a), sha(b))
        sign_log = self.work / "sign.calls"
        self.assertEqual(sign_log.read_text().splitlines(), ["sign"])
        self.artifact("build", c, FINGERPRINT, MOCK_GO_BODY="B")
        self.assertNotEqual(sha(a), sha(c))
        self.assertEqual(sign_log.read_text().splitlines(), ["sign", "sign"])
        cache = self.prefix(self.isolated) / "artifact-cache"
        cached_a = next(path for path in cache.glob("*/dev-console") if sha(path) == sha(a))
        cached_b = next(path for path in cache.glob("*/dev-console") if sha(path) == sha(c))
        shutil.copyfile(cached_b, cached_a)
        shutil.copyfile(cached_b.parent / "sha256", cached_a.parent / "sha256")
        self.artifact("build", self.work / "wrong-body", FINGERPRINT, error="與目前建置內容不符")
        write_image(cached_a, "A", damaged=True)
        (cached_a.parent / "sha256").write_text(sha(cached_a) + "\n")
        self.artifact("build", self.work / "fail", FINGERPRINT, error="快取成品未通過完整驗證")
        self.assertEqual(sign_log.read_text().splitlines(), ["sign", "sign"])
        binary = self.prefix(self.isolated) / "bin/dev-console"
        binary.parent.mkdir()
        self.artifact("build", binary, FINGERPRINT, error="現用目錄須走 apply")
        case_alias = self.isolated.with_name(self.isolated.name.upper())
        if case_alias.exists() and case_alias.samefile(self.isolated):
            case_bin = self.prefix(case_alias) / "bin/dev-console"
            self.artifact("build", case_bin, FINGERPRINT, error="現用目錄須走 apply")

    def test_real_home_guard_aliases_loaded_and_active_connections(self):
        home = self.protected
        self.artifact("configure", TEAM, "verifier", home=home)
        prefix = self.prefix(home)
        binary = prefix / "bin/dev-console"
        binary.parent.mkdir()
        write_image(binary, "A")
        a = sha(binary)
        image = self.work / "B"
        write_image(image, "B")
        b = self.staged(image, home=home)
        (prefix / "install.env").write_text("DC_LABEL_PREFIX=com.example.fixture\n")
        plist = home / f"Library/LaunchAgents/{LABEL}.plist"
        plist.parent.mkdir(parents=True)
        plist.write_bytes(plistlib.dumps({"ProgramArguments": [str(binary)], "EnvironmentVariables": {
            "DC_LISTEN_ADDR": "127.0.0.1:17692", "DC_HOOK_ADDR": "127.0.0.1:17693"}}))
        alias = self.work / "alias"
        alias.symlink_to(home, target_is_directory=True)
        self.run_command("install.sh", home=alias, NO_LOAD="1", error="分段更新")
        self.run_command("install.sh", home=self.work / "missing/../login-home", error="不可含 ..")
        outside = self.isolated / ".local"
        outside.mkdir()
        (outside / "share").symlink_to(home / ".local/share", target_is_directory=True)
        self.run_command("install.sh", error="須為實體目錄")
        self.artifact("check", b, a, home=home)
        self.assertFalse((self.work / "read.calls").exists())
        for modes, error in (({"MOCK_WEB": "loaded"}, "仍載入"), ({"MOCK_WEB": "unknown"}, "已卸載"),
                             ({"MOCK_SOCKET": "active"}, "仍有連線"), ({"MOCK_SOCKET": "unknown"}, "狀態未知")):
            self.artifact("apply", b, a, "--offline", home=home, error=error, **modes)
            self.assertEqual(sha(binary), a)
        case_alias = home.with_name(home.name.upper())
        if case_alias.exists() and case_alias.samefile(home):
            self.run_command("install.sh", home=case_alias, NO_LOAD="1", error="分段更新")
            self.artifact("apply", b, a, "--offline", home=case_alias, error="仍載入", MOCK_WEB="loaded")
            self.assertEqual(sha(binary), a)
        hardlink = self.work / "dev-console"
        os.link(binary, hardlink)
        valid_plist = plist.read_bytes()
        other_program = plistlib.loads(valid_plist)
        other_program["ProgramArguments"][0] = str(hardlink)
        plist.write_bytes(plistlib.dumps(other_program))
        self.artifact("apply", b, a, "--offline", home=home, error="路徑與目標不同")
        self.assertEqual(sha(binary), a)
        plist.write_bytes(valid_plist)
        self.artifact("apply", b, a, "--offline", home=home)
        self.assertEqual(sha(binary), b)
        read_log = (self.work / "read.calls").read_text()
        self.assertIn("-iTCP:17692", read_log)
        self.assertIn("-iTCP:17693", read_log)

    def test_legacy_install_locks_against_enrollment_until_it_exits(self):
        hold = self.work / "hold"
        env = {**self.env, "TARGET_HOME": str(self.protected), "NO_LOAD": "1", "MOCK_HOLD_BUILD": str(hold)}
        with subprocess.Popen([str(self.repo / "install.sh")], text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env) as install:
            try:
                deadline = time.monotonic() + 5
                while not hold.exists() and install.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(hold.exists(), "legacy build did not start")
                self.artifact("configure", TEAM, "verifier", home=self.protected, error="成品作業持鎖")
            finally:
                hold.with_suffix(".stop").touch()
            install.communicate(timeout=5)
            self.assertNotEqual(install.returncode, 0)
        self.artifact("configure", TEAM, "verifier", home=self.protected)
        self.assertFalse((self.prefix(self.protected) / "bin/dev-console").exists())


if __name__ == "__main__":
    if sys.argv[1:2] == ["--mock"]:
        sys.exit(mock_tool(sys.argv[2], sys.argv[3:]))
    unittest.main()
