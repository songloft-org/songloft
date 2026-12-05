#!/usr/bin/env python3
import argparse
import json
import os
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

        var, scratch, music = (root / name for name in ("var", "tmp", "music folder"))
        for directory in (var, scratch, music):
            directory.mkdir()
        main = root / "cmd/main"
        if port != 58091:
            # A local developer may already have Songloft on the packaged port.
            main.write_text(main.read_text().replace("port=58091", f"port={port}"))
        env = dict(os.environ, TRIM_APPDEST=str(target), TRIM_PKGVAR=str(var), TRIM_PKGTMP=str(scratch),
                   TRIM_DATA_ACCESSIBLE_PATHS=str(music))
        for name in ("TRIM_API_TOKEN", "BASE_PATH", "LISTEN_PORT", "IN_DOCKER", "MUSIC_DIR",
                     "ADMIN_USERNAME", "ADMIN_PASSWORD"):
            env.pop(name, None)

        def launch(command, expected=0):
            result = subprocess.run([main, command], env=env, timeout=30)
            assert result.returncode == expected, (command, result.returncode)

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

        launch("status", 3)
        try:
            launch("start")
            launch("status")
            request("/api/v1/health")
            assert request("/api/v1/version")["build_type"] == "full"
            assert request("/fnos/")[1].endswith("/fnos/setup")
            request("/api/v1/settings/fnos-library", status=401)
            tokens = request("/api/v1/auth/login", method="POST", body={"username": "admin", "password": "admin"})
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

            launch("stop")
            launch("status", 3)
            music.rename(root / "unavailable")
            env["TRIM_DATA_ACCESSIBLE_PATHS"] = ""
            launch("start")
            assert request("/fnos/")[1].endswith("/fnos/setup")
            assert request("/api/v1/settings/music-path")["path"] == str(music)
            request("/api/v1/scan", method="POST", body={})
            wait_scan("failed")
            with sqlite3.connect(var / "songloft.db") as db:
                assert db.execute("SELECT id FROM songs WHERE file_path = ?", (str(mp3),)).fetchone() == (song_id,)
        finally:
            launch("stop")
        launch("status", 3)
        print("Verified fnOS package lifecycle, Web setup, SQLite, directory authorization and FFmpeg")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Smoke test an FPK on the matching Linux architecture")
    parser.add_argument("package", type=Path)
    parser.add_argument("--port", type=int, default=58091)
    args = parser.parse_args()
    smoke(args.package, args.port)
