#!/usr/bin/env python3
import argparse
import json
import os
import secrets
import socket
import sqlite3
import subprocess
import tarfile
import tempfile
import time
import urllib.error
import urllib.request
import wave
from pathlib import Path


def smoke(package, port):
    with tempfile.TemporaryDirectory(prefix="fnos-smoke-") as temp:
        root = Path(temp)
        with tarfile.open(package) as archive:
            archive.extractall(root, filter="data")
        target = root / "target"
        with tarfile.open(root / "app.tgz") as archive:
            archive.extractall(target, filter="data")

        manifest = dict(line.strip().split("=", 1) for line in (root / "manifest").read_text().splitlines()
                        if "=" in line)
        manifest = {key.strip(): value.strip() for key, value in manifest.items()}
        entries = json.loads((target / "ui/config").read_text())[".url"]
        assert list(entries) == [manifest["desktop_applaunchname"]], entries
        entry, = entries.values()
        assert entry["url"] == "/fnos/"
        assert entry["port"] == manifest["service_port"] == "${wizard_port}"
        assert manifest["os_min_version"] == "1.2.1200"
        for phase in ("install", "config", "upgrade"):
            steps = json.loads((root / "wizard" / phase).read_text())
            fields = {item["field"]: item for step in steps for item in step["items"] if "field" in item}
            assert fields["wizard_port"]["initValue"] == "58091"
            assert fields["wizard_username"]["initValue"] == "admin"
            assert fields["wizard_password"]["type"] == "password"
            assert not fields["wizard_password"].get("initValue")

        var, scratch, music = (root / name for name in ("var", "tmp", "music folder"))
        for directory in (var, scratch, music):
            directory.mkdir()
        credentials = {"username": "nas-admin", "password": secrets.token_urlsafe() + " '$() 音乐"}
        env = dict(os.environ, TRIM_APPDEST=str(target), TRIM_PKGVAR=str(var), TRIM_PKGTMP=str(scratch),
                   TRIM_DATA_ACCESSIBLE_PATHS=str(music), TRIM_TEMP_LOGFILE=str(scratch / "error"),
                   wizard_port=str(port), wizard_username=credentials["username"],
                   wizard_password=credentials["password"])
        for name in ("TRIM_API_TOKEN", "BASE_PATH", "LISTEN_PORT", "IN_DOCKER", "MUSIC_DIR",
                     "ADMIN_USERNAME", "ADMIN_PASSWORD"):
            env.pop(name, None)

        def launch(script, *args, expected=0, **overrides):
            result = subprocess.run([root / "cmd" / script, *args], env={**env, **overrides}, timeout=45)
            assert result.returncode == expected, (script, args, result.returncode)

        base = f"http://127.0.0.1:{port}"
        token = ""

        def request(path, *, method="GET", body=None, status=200):
            headers = {"Authorization": f"Bearer {token}"} if token else {}
            if body is not None:
                headers["Content-Type"] = "application/json"
            req = urllib.request.Request(base + path, method=method, headers=headers,
                                         data=None if body is None else json.dumps(body).encode())
            try:
                with urllib.request.urlopen(req, timeout=5) as res:
                    assert res.status == status, (path, res.status)
                    if res.headers.get_content_type() == "application/json":
                        return json.load(res)
                    return res.read(), res.url
            except urllib.error.HTTPError as exc:
                assert exc.code == status, (path, exc.code, exc.read())

        def wait_scan(expected):
            until = time.monotonic() + 15
            while time.monotonic() < until:
                progress = request("/api/v1/scan/progress")
                if progress["status"] in ("completed", "failed", "cancelled"):
                    assert progress["status"] == expected, progress
                    return
                time.sleep(0.2)
            raise AssertionError("Songloft scan did not finish")

        wav = root / "sample.wav"
        with wave.open(str(wav), "wb") as fixture:
            fixture.setparams((1, 2, 44100, 44100, "NONE", "not compressed"))
            fixture.writeframes(b"\0" * 88200)
        mp3 = music / "sample.mp3"
        subprocess.run([target / "bin/ffmpeg", "-loglevel", "error", "-i", wav,
                        "-codec:a", "libmp3lame", mp3], check=True)
        codec = subprocess.check_output([target / "bin/ffprobe", "-v", "error",
                                         "-show_entries", "stream=codec_name", "-of", "csv=p=0", mp3])
        assert codec.strip() == b"mp3", codec
        mtime = time.time() - 60
        os.utime(mp3, (mtime, mtime))

        launch("install_init", expected=1, wizard_password="")
        launch("install_init", expected=1, wizard_password="音" * 25)
        launch("install_init", expected=1, wizard_port="65536")
        launch("install_init")
        launch("config_callback")
        launch("main", "status", expected=3)
        try:
            launch("main", "start")
            launch("main", "status")
            request("/api/v1/health")
            assert request("/api/v1/version")["build_type"] == "full"
            assert request(entry["url"])[1].endswith("/fnos/setup")
            request("/api/v1/settings/fnos-library", status=401)
            request("/api/v1/auth/login", method="POST", body={"username": "admin", "password": "admin"}, status=401)
            tokens = request("/api/v1/auth/login", method="POST", body=credentials)
            token = tokens["access_token"]
            assert request("/api/v1/settings/fnos-library")["paths"] == [str(music)]
            settings = request("/api/v1/settings/music-path")
            request("/api/v1/settings/music-path", method="PUT", body={**settings, "path": str(root)}, status=400)
            assert request("/api/v1/settings/music-path") == settings
            # The package's default exclusions include directories named 'tmp'.
            request("/api/v1/settings/music-path", method="PUT",
                    body={**settings, "path": str(music), "exclude_dirs": []})
            request("/api/v1/scan", method="POST", body={})
            wait_scan("completed")
            html, url = request("/fnos/")
            assert url == base + "/" and b"lynx-view" in html
            with sqlite3.connect(var / "songloft.db") as db:
                song_id, = db.execute("SELECT id FROM songs WHERE file_path = ?", (str(mp3),)).fetchone()

            with socket.create_server(("127.0.0.1", 0)) as occupied:
                new_port = str(occupied.getsockname()[1])
                launch("config_callback", expected=1, wizard_port=new_port)
                request("/api/v1/health")
            launch("config_callback", expected=1, wizard_password="")
            request("/api/v1/health")

            new_credentials = {"username": "music-admin", "password": secrets.token_urlsafe()}
            env.update(wizard_port=new_port, wizard_username=new_credentials["username"],
                       wizard_password=new_credentials["password"])
            launch("config_callback")
            try:
                request("/api/v1/health")
            except urllib.error.URLError:
                pass
            else:
                raise AssertionError("Old service port is still open")
            base = f"http://127.0.0.1:{new_port}"
            token = ""
            request("/api/v1/auth/login", method="POST", body=credentials, status=401)
            tokens = request("/api/v1/auth/login", method="POST", body=new_credentials)
            token = tokens["access_token"]
            assert request(entry["url"])[1] == base + "/"
            assert request("/api/v1/settings/music-path")["path"] == str(music)

            launch("main", "stop")
            launch("main", "status", expected=3)
            launch("upgrade_init")
            music.rename(root / "unavailable")
            env["TRIM_DATA_ACCESSIBLE_PATHS"] = ""
            launch("main", "start")
            tokens = request("/api/v1/auth/login", method="POST", body=new_credentials)
            token = tokens["access_token"]
            assert request("/fnos/")[1].endswith("/fnos/setup")
            assert request("/api/v1/settings/music-path")["path"] == str(music)
            request("/api/v1/scan", method="POST", body={})
            wait_scan("failed")
            with sqlite3.connect(var / "songloft.db") as db:
                assert db.execute("SELECT id FROM songs WHERE file_path = ?", (str(mp3),)).fetchone() == (song_id,)
        finally:
            launch("main", "stop")
        launch("main", "status", expected=3)
        print("Verified fnOS desktop entry, wizards, service reconfiguration, Web setup, SQLite, directory authorization and FFmpeg")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Smoke test an FPK on the matching Linux architecture")
    parser.add_argument("package", type=Path)
    parser.add_argument("--port", type=int, default=58091)
    args = parser.parse_args()
    smoke(args.package, args.port)
