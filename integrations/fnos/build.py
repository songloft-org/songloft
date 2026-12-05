#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
import platform
import re
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path


PACKAGE = Path(__file__).resolve().parent
ARCHITECTURES = {"amd64": ("x86", 62), "arm64": ("arm", 183)}
FNPACK = {
    "x86_64": ("amd64", "f1c8579c161b4dea79cbe193343a32a52b238a77312c73ade7672880408a0269"),
    "aarch64": ("arm", "443a8020576e415f753f1e9ef672ab168b00c9de8530f50d25fd8707797190ce"),
}
# Linux scratch images published by ffmpeg-builder at 974579e0783bf5708334e19148413fb959c2a648.
# Each image has one layer per executable. The layer digests pin the exact bytes.
FFMPEG_LAYERS = {
    "amd64": (
        "ee43954155b77b5b17bc708791718df4e40e1759e17ba9ee8b8650766d4fbf7d",
        "6327851daff95cf50198d41524ef07eeb299073c757ce520d2d5ccba012f673b",
    ),
    "arm64": (
        "97f0df941c6a0c619f1e531976e1bee40c7d26f73b6cbe854ec61e6987547aad",
        "c9a50f0f3ccfa70429d56228ea5f711e2f52b719b416b3bd397879cad8d9d4fe",
    ),
}


def download(url, destination, token=None):
    configuration = f'header = "Authorization: Bearer {token}"\n' if token else ""
    subprocess.run(
        ["curl", "-fsSL", "--retry", "3", "--max-time", "240", "--config", "-", "-o", destination, url],
        input=configuration, text=True, check=True,
    )


def check_digest(path, expected):
    with path.open("rb") as file:
        if hashlib.file_digest(file, "sha256").hexdigest() != expected:
            raise ValueError(f"SHA-256 mismatch for {path.name}")


def check_binary(path, machine):
    with path.open("rb") as file:
        header = file.read(20)
    if header[:6] != b"\x7fELF\x02\x01" or int.from_bytes(header[18:20], "little") != machine:
        raise ValueError(f"Unexpected architecture for {path.name}")
    headers = subprocess.check_output(["readelf", "-lW", "-dW", path], text=True)
    if " INTERP " in headers or "(NEEDED)" in headers:
        raise ValueError(f"{path.name} requires host libraries")


def install_media(arch, cache, work, destination):
    layers = FFMPEG_LAYERS[arch]
    for tool, digest in zip(("ffmpeg", "ffprobe"), layers, strict=True):
        layer = cache / digest if cache else work / digest
        if not layer.is_file():
            layer = work / digest
            token = json.loads(subprocess.check_output([
                "curl", "-fsSL", "--retry", "3", "--max-time", "30",
                "https://auth.docker.io/token?service=registry.docker.io&scope=repository:hanxi/ffmpeg:pull",
            ]))["token"]
            download(f"https://registry-1.docker.io/v2/hanxi/ffmpeg/blobs/sha256:{digest}", layer, token)
        check_digest(layer, digest)
        with tarfile.open(layer) as archive:
            files = [entry for entry in archive.getmembers()
                     if entry.isfile() and entry.name.removeprefix("./") == tool]
            if len(files) != 1:
                raise ValueError(f"Expected a single {tool} in {digest}")
            with archive.extractfile(files[0]) as source, (destination / tool).open("wb") as output:
                shutil.copyfileobj(source, output)
        (destination / tool).chmod(0o755)


def pack(fnpack, stage, signed):
    command = [fnpack, "build"]
    if not signed:
        subprocess.run([*command, "--nosign"], cwd=stage, check=True)
        return

    env = os.environ.copy()
    key = env.pop("FNOS_FPK_PRIVATE_KEY", "")
    cert = env.pop("FNOS_FPK_CERTIFICATE", "")
    if not key or not cert:
        raise ValueError("Configure FNOS_FPK_PRIVATE_KEY and FNOS_FPK_CERTIFICATE for the stable release")
    with os.fdopen(os.memfd_create("fnos-key"), "w+b") as key_file, \
            os.fdopen(os.memfd_create("fnos-cert"), "w+b") as cert_file:
        for pem, material in ((key_file, key), (cert_file, cert)):
            pem.write(material.encode())
            pem.flush()
            pem.seek(0)
        key_fd, cert_fd = key_file.fileno(), cert_file.fileno()
        subprocess.run([*command, "--key", f"/proc/self/fd/{key_fd}",
                        "--cert", f"/proc/self/fd/{cert_fd}"], cwd=stage, env=env,
                       pass_fds=(key_fd, cert_fd), check=True)


def build(args):
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", args.version):
        raise ValueError("FPK version must be numeric X.Y.Z")
    fnos_arch, machine = ARCHITECTURES[args.arch]
    args.output.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="fnos-") as temp:
        work = Path(temp)
        stage = work / "songloft-native"
        stage.mkdir()
        for folder in ("app", "cmd", "config", "wizard"):
            shutil.copytree(PACKAGE / folder, stage / folder)
        # fnOS saves and injects the same fields for each of these lifecycle stages.
        for phase in ("config", "upgrade"):
            shutil.copyfile(stage / "wizard/install", stage / "wizard" / phase)
        manifest = (PACKAGE / "manifest").read_text(encoding="utf-8")
        manifest = manifest.replace("version=0.0.0", f"version={args.version}")
        manifest = manifest.replace("platform=x86", f"platform={fnos_arch}")
        (stage / "manifest").write_text(manifest, encoding="utf-8")
        images = stage / "app/ui/images"
        images.mkdir()
        for size, name in ((64, "ICON.PNG"), (256, "ICON_256.PNG")):
            subprocess.run(["convert", PACKAGE.parents[1] / "docs/public/logo.png", "-resize",
                            f"{size}x{size}!", stage / name], check=True)
            shutil.copyfile(stage / name, images / f"icon_{size}.png")

        destination = stage / "app/bin"
        destination.mkdir()
        shutil.copyfile(args.backend, destination / "songloft").chmod(0o755)
        install_media(args.arch, args.ffmpeg_cache, work, destination)
        for tool in ("songloft", "ffmpeg", "ffprobe"):
            check_binary(destination / tool, machine)
        shutil.copyfile(PACKAGE / "FFmpeg-NOTICE.txt", stage / "app/FFmpeg-NOTICE.txt")
        shutil.copyfile(PACKAGE / "COPYING.FFmpeg", stage / "app/COPYING.FFmpeg")

        fnpack = work / "fnpack"
        tool_arch, digest = FNPACK[platform.machine()]
        download(f"https://static2.fnnas.com/fnpack/fnpack-1.3.4-linux-{tool_arch}", fnpack)
        check_digest(fnpack, digest)
        fnpack.chmod(0o755)
        pack(fnpack, stage, args.signed)

        package = stage / "songloft-native.fpk"
        with tarfile.open(package) as archive:
            fields = dict(line.split("=", 1) for line in
                          archive.extractfile("manifest").read().decode().splitlines() if "=" in line)
            fields = {key.strip(): value.strip() for key, value in fields.items()}
            if fields.get("platform") != fnos_arch or fields.get("version") != args.version:
                raise ValueError("Packaged manifest does not match the requested version and platform")
            if args.signed:
                for name in ("signature.json", "checksums.json", "developer.crt"):
                    archive.getmember(f"META-INF/{name}")
            with tarfile.open(fileobj=archive.extractfile("app.tgz"), mode="r|gz") as app:
                executable_members = {item.name for item in app if item.isfile() and item.mode & 0o111}
            if not {f"bin/{tool}" for tool in ("songloft", "ffmpeg", "ffprobe")} <= executable_members:
                raise ValueError("Package lacks executable application files")
        output = args.output / f"songloft-fnos-{args.arch}.fpk"
        shutil.copyfile(package, output)
        print(output)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Build a Songloft native fnOS package")
    parser.add_argument("--arch", choices=ARCHITECTURES, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--backend", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--ffmpeg-cache", type=Path, help="Directory with verified OCI layers named by SHA-256")
    parser.add_argument("--signed", action="store_true")
    build(parser.parse_args())
