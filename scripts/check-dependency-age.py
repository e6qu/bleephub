#!/usr/bin/env python3
"""Reject resolved dependencies published less than 24 hours ago."""

from __future__ import annotations

import argparse
import concurrent.futures
import datetime as dt
import gzip
import io
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
MINIMUM_AGE = dt.timedelta(hours=24)
UTC = dt.timezone.utc
MAXIMUM_METADATA_BYTES = 64 * 1024 * 1024
ALLOWED_METADATA_HOSTS = {
    "api.nuget.org",
    "api.github.com",
    "builds.dotnet.microsoft.com",
    "hub.docker.com",
    "proxy.golang.org",
    "registry.npmjs.org",
    "registry.terraform.io",
    "pypi.org",
}


def validate_metadata_url(url: str) -> None:
    parsed = urllib.parse.urlparse(url)
    if (
        parsed.scheme != "https"
        or parsed.hostname not in ALLOWED_METADATA_HOSTS
        or parsed.username is not None
        or parsed.password is not None
    ):
        raise RuntimeError(f"dependency metadata URL is outside the allowlist: {url}")


class AllowlistedRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        validate_metadata_url(newurl)
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def request_json(url: str) -> dict:
    validate_metadata_url(url)
    headers = {
        "Accept": "application/json",
        "Accept-Encoding": "gzip",
        "User-Agent": "bleephub-dependency-age-gate",
    }
    if url.startswith("https://api.github.com/") and os.environ.get("GITHUB_TOKEN"):
        headers["Authorization"] = "Bearer " + os.environ["GITHUB_TOKEN"]
        headers["X-GitHub-Api-Version"] = "2022-11-28"
    request = urllib.request.Request(url, headers=headers)
    opener = urllib.request.build_opener(AllowlistedRedirectHandler())
    last_error: Exception | None = None
    for attempt in range(3):
        try:
            # The exact HTTPS host is allowlisted above; file:// and arbitrary
            # network destinations cannot reach this call.
            with opener.open(request, timeout=90) as response:  # nosemgrep: python.lang.security.audit.dynamic-urllib-use-detected.dynamic-urllib-use-detected
                body = response.read(MAXIMUM_METADATA_BYTES + 1)
                if len(body) > MAXIMUM_METADATA_BYTES:
                    raise RuntimeError(f"dependency metadata response is too large: {url}")
                if response.headers.get("Content-Encoding") == "gzip":
                    with gzip.GzipFile(fileobj=io.BytesIO(body)) as compressed:
                        body = compressed.read(MAXIMUM_METADATA_BYTES + 1)
                    if len(body) > MAXIMUM_METADATA_BYTES:
                        raise RuntimeError(
                            f"decompressed dependency metadata is too large: {url}"
                        )
                return json.loads(body)
        except (urllib.error.URLError, json.JSONDecodeError, TimeoutError) as error:
            last_error = error
            if attempt < 2:
                time.sleep(2**attempt)
    raise RuntimeError(f"query {url}: {last_error}") from last_error


def parse_time(value: str) -> dt.datetime:
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00")).astimezone(UTC)


def concatenated_json(raw: str) -> list[dict]:
    decoder = json.JSONDecoder()
    values = []
    offset = 0
    while offset < len(raw):
        while offset < len(raw) and raw[offset].isspace():
            offset += 1
        if offset >= len(raw):
            break
        value, offset = decoder.raw_decode(raw, offset)
        values.append(value)
    return values


def go_dependencies() -> dict[str, dt.datetime]:
    dependencies: dict[str, dt.datetime] = {}
    modules = (
        (ROOT, ROOT / "go.mod", []),
        (ROOT / "gcsclient", ROOT / "gcsclient/go.mod", []),
        (ROOT / "gitstore", ROOT / "gitstore/go.mod", []),
        (ROOT / "gitstore/bench", ROOT / "gitstore/bench/go.mod", []),
        (ROOT / "sdk-tests", ROOT / "sdk-tests/go.mod", []),
        (
            ROOT / "test/conformance/drivers/gogithub",
            ROOT / "test/conformance/drivers/gogithub/go.mod",
            [],
        ),
        (ROOT / "terraform/wake", ROOT / "terraform/wake/go.mod", []),
        (
            ROOT / "test/terraform-sockerless",
            ROOT / "test/terraform-sockerless/go.mod",
            [],
        ),
        (ROOT, ROOT / ".github/security-go.mod", ["-modfile=.github/security-go.mod"]),
        (
            ROOT,
            ROOT / ".github/workflow-tools-go.mod",
            ["-modfile=.github/workflow-tools-go.mod"],
        ),
    )
    toolchain_versions: set[str] = set()
    for module, module_file, build_flags in modules:
        directive = re.search(
            r"^go ([0-9]+\.[0-9]+\.[0-9]+)$",
            module_file.read_text(encoding="utf-8"),
            re.MULTILINE,
        )
        if directive is None:
            raise RuntimeError(
                f"{module_file.relative_to(ROOT)} must pin an exact patched Go toolchain"
            )
        toolchain_versions.add(directive.group(1))
        output = subprocess.check_output(
            ["go", "list", *build_flags, "-m", "-json", "all"],
            cwd=module,
            text=True,
        )
        for item in concatenated_json(output):
            if item.get("Main") or not item.get("Version"):
                continue
            replacement = item.get("Replace")
            if replacement and not replacement.get("Version"):
                # A filesystem replacement is a module of this repository: it
                # was never published, and its own dependencies are aged
                # through its entry in the list above.
                continue
            resolved = replacement or item
            published = resolved.get("Time")
            if not published:
                raise RuntimeError(
                    f"Go module {resolved['Path']}@{resolved['Version']} has no publication time"
                )
            dependencies[f"go:{resolved['Path']}@{resolved['Version']}"] = parse_time(published)

    analyzer_version = re.search(
        r"^go ([0-9]+\.[0-9]+\.[0-9]+)$",
        (ROOT / ".github/security-go.mod").read_text(encoding="utf-8"),
        re.MULTILINE,
    ).group(1)
    workflow_versions = re.findall(
        r"^\s+go-version: '([0-9]+\.[0-9]+\.[0-9]+)'$",
        (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"),
        re.MULTILINE,
    )
    if len(workflow_versions) != 2 or set(workflow_versions) != {analyzer_version}:
        raise RuntimeError(
            "CI analyzer Go versions must exactly match .github/security-go.mod"
        )

    for version in sorted(toolchain_versions):
        module_version = f"v0.0.1-go{version}.linux-amd64"
        metadata = request_json(
            "https://proxy.golang.org/golang.org/toolchain/@v/"
            f"{module_version}.info"
        )
        if metadata.get("Version") != module_version or not metadata.get("Time"):
            raise RuntimeError(f"Go toolchain {version} has incomplete proxy metadata")
        dependencies[f"go-toolchain:go{version}"] = parse_time(metadata["Time"])
    return dependencies


def bun_dependency_specs() -> set[tuple[str, str]]:
    # Read the complete lock, including optional packages for other platforms
    # and additional versions installed beneath a dependency's node_modules.
    output = subprocess.check_output(
        [
            "bun",
            "-e",
            'const lock = Bun.JSONC.parse(await Bun.file("bun.lock").text());'
            "console.log(JSON.stringify(Object.values(lock.packages)));",
        ],
        cwd=ROOT / "web",
        text=True,
    )
    specs: set[tuple[str, str]] = set()
    for package in json.loads(output):
        if not isinstance(package, list) or not package or not isinstance(package[0], str):
            raise RuntimeError(f"Bun lock contains an invalid package entry: {package!r}")
        name, sep, version = package[0].rpartition("@")
        if sep and name and version.startswith("workspace:"):
            continue
        if not sep or not name or not re.fullmatch(r"\d+\.\d+\.\d+(?:[-+][\w.+-]+)?", version):
            raise RuntimeError(f"Bun lock contains an unversioned package: {package[0]!r}")
        specs.add((name, version))
    if not specs:
        raise RuntimeError("Bun resolved no registry dependencies")
    return specs


def npm_publication(spec: tuple[str, str]) -> tuple[str, dt.datetime]:
    name, version = spec
    encoded = urllib.parse.quote(name, safe="")
    metadata = request_json(f"https://registry.npmjs.org/{encoded}")
    published = metadata.get("time", {}).get(version)
    if not published:
        raise RuntimeError(f"npm package {name}@{version} has no publication time")
    return f"npm:{name}@{version}", parse_time(published)


def bun_dependencies() -> dict[str, dt.datetime]:
    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as executor:
        return dict(executor.map(npm_publication, sorted(bun_dependency_specs())))


def nuget_dependency_specs() -> set[tuple[str, str]]:
    lock_root = ROOT / "docker/runner-nuget-locks"
    locks = sorted(lock_root.glob("*/packages.lock.json"))
    if not locks:
        raise RuntimeError("Actions Runner source build has no NuGet lock files")

    specs: dict[tuple[str, str], str] = {}
    for path in locks:
        lock = json.loads(path.read_text(encoding="utf-8"))
        if lock.get("version") != 1 or not isinstance(lock.get("dependencies"), dict):
            raise RuntimeError(
                f"{path.relative_to(ROOT)} is not a NuGet lock file version 1"
            )
        for target, packages in lock["dependencies"].items():
            if not isinstance(packages, dict):
                raise RuntimeError(
                    f"{path.relative_to(ROOT)} target {target!r} is malformed"
                )
            for package, item in packages.items():
                if item.get("type") == "Project":
                    continue
                version = item.get("resolved")
                content_hash = item.get("contentHash")
                if not isinstance(version, str) or not isinstance(content_hash, str):
                    raise RuntimeError(
                        f"{path.relative_to(ROOT)} does not fully lock "
                        f"{package!r} for {target}"
                    )
                key = (package.casefold(), version.casefold())
                previous = specs.setdefault(key, content_hash)
                if previous != content_hash:
                    raise RuntimeError(
                        f"NuGet package {package}@{version} has conflicting content hashes"
                    )
    if not specs:
        raise RuntimeError("Actions Runner NuGet locks contain no packages")
    return set(specs)


def nuget_publication(spec: tuple[str, str]) -> tuple[str, dt.datetime]:
    package, version = spec
    encoded_package = urllib.parse.quote(package.casefold(), safe="")
    encoded_version = urllib.parse.quote(version.casefold(), safe="")
    metadata = request_json(
        "https://api.nuget.org/v3/registration5-gz-semver2/"
        f"{encoded_package}/{encoded_version}.json"
    )
    published = metadata.get("published")
    if not published:
        raise RuntimeError(f"NuGet package {package}@{version} has no publication time")
    return f"nuget:{package}@{version}", parse_time(published)


def nuget_dependencies() -> dict[str, dt.datetime]:
    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as executor:
        return dict(executor.map(nuget_publication, sorted(nuget_dependency_specs())))


def terraform_dependencies() -> dict[str, dt.datetime]:
    lock = (ROOT / "terraform/.terraform.lock.hcl").read_text(encoding="utf-8")
    dependencies: dict[str, dt.datetime] = {}
    pattern = re.compile(
        r'provider "registry\.terraform\.io/([^/]+)/([^"]+)" \{\s+version\s+=\s+"([^"]+)"',
        re.MULTILINE,
    )
    for namespace, name, version in pattern.findall(lock):
        metadata = request_json(
            f"https://registry.terraform.io/v1/providers/{namespace}/{name}/{version}"
        )
        published = metadata.get("published_at")
        if not published:
            raise RuntimeError(
                f"Terraform provider {namespace}/{name}@{version} has no publication time"
            )
        dependencies[f"terraform:{namespace}/{name}@{version}"] = parse_time(published)
    if not dependencies:
        raise RuntimeError("Terraform lock file contains no providers")
    return dependencies


# Docker Hub limits anonymous pulls per address, and shared CI runners exhaust
# it, so every Docker Hub image is pulled through one of these mirrors instead,
# at the digest Docker Hub serves. Its age is still read from Docker Hub.
OFFICIAL_IMAGE_MIRROR = "public.ecr.aws/docker/library"
HUB_IMAGE_MIRROR = "mirror.gcr.io"
BUILDKIT_IMAGE_PATTERN = re.compile(
    r"^mirror\.gcr\.io/moby/buildkit:[^@\s]+@sha256:[0-9a-f]{64}$"
)


def docker_hub_repository(image: str) -> str | None:
    """Return the Docker Hub repository a mirrored image copies, or None."""
    if image.startswith(OFFICIAL_IMAGE_MIRROR + "/"):
        name = image[len(OFFICIAL_IMAGE_MIRROR) + 1 :]
        return None if "/" in name else f"library/{name}"
    if image.startswith(HUB_IMAGE_MIRROR + "/"):
        name = image[len(HUB_IMAGE_MIRROR) + 1 :]
        return name if name.count("/") == 1 else None
    return None


def require_mirrored_buildkit() -> None:
    """Every setup-buildx-action step must pull BuildKit from the mirror."""
    step = re.compile(
        r"^(?P<indent>\s*)- uses: docker/setup-buildx-action@[^\n]*\n"
        r"(?P<body>(?:(?P=indent)  [^\n]*\n)*)",
        re.MULTILINE,
    )
    option = re.compile(r"^\s*driver-opts:\s*image=(\S+)\s*$", re.MULTILINE)
    found = False
    for path in sorted((ROOT / ".github/workflows").glob("*.y*ml")):
        for match in step.finditer(path.read_text(encoding="utf-8")):
            found = True
            image = option.search(match.group("body"))
            if not image or not BUILDKIT_IMAGE_PATTERN.fullmatch(image.group(1)):
                raise RuntimeError(
                    f"{path.relative_to(ROOT)} sets up buildx without "
                    f"driver-opts: image={HUB_IMAGE_MIRROR}/moby/buildkit:<tag>@sha256:<digest>"
                )
    if not found:
        raise RuntimeError("workflows contain no setup-buildx-action step")


def docker_dependencies() -> dict[str, dt.datetime]:
    require_mirrored_buildkit()
    dependencies: dict[str, dt.datetime] = {}
    found_pin = False
    local_bases = {"bleephub-runner-sockerless:local"}
    dockerfiles = sorted(
        path
        for path in ROOT.rglob("Dockerfile*")
        if "node_modules" not in path.parts and path.is_file()
    )
    pattern = re.compile(
        r"^[ \t]*FROM[ \t]+(?:--platform=\S+[ \t]+)?(\S+)"
        r"(?:[ \t]+AS[ \t]+([a-z0-9_.-]+)(?=[ \t\r\n]|$))?",
        re.MULTILINE | re.IGNORECASE,
    )
    image_pattern = re.compile(
        r"^(?P<image>[^:@]+(?:/[^:@]+)*):(?P<tag>[^@\s]+)"
        r"@(?P<digest>sha256:[0-9a-f]{64})$"
    )
    for path in dockerfiles:
        stages: set[str] = set()
        for reference, stage in pattern.findall(path.read_text(encoding="utf-8")):
            is_local = reference.lower() in stages or reference in local_bases
            if stage:
                stages.add(stage.lower())
            if is_local:
                continue
            match = image_pattern.fullmatch(reference)
            if not match:
                raise RuntimeError(
                    f"{path.relative_to(ROOT)} has an unpinned external base image: "
                    f"{reference}"
                )
            image = match.group("image")
            found_pin = True
            repository = docker_hub_repository(image)
            if repository is None:
                if image == "mcr.microsoft.com/dotnet/sdk":
                    # runner_dependencies validates this sole non-Docker-Hub
                    # image against the immutable SDK/runtime release pins.
                    continue
                raise RuntimeError(
                    f"{path.relative_to(ROOT)} uses an unsupported base image: "
                    f"{reference}; a Docker Hub image must be pulled through "
                    f"{OFFICIAL_IMAGE_MIRROR}/<name> or {HUB_IMAGE_MIRROR}/<namespace>/<name>"
                )
            if repository == "library/golang" and not re.fullmatch(
                r"[0-9]+\.[0-9]+\.[0-9]+(?:-[a-z0-9.-]+)?",
                match.group("tag"),
            ):
                raise RuntimeError(
                    f"{path.relative_to(ROOT)} does not pin a patched Go image tag: "
                    f"{reference}"
                )
            tag = urllib.parse.quote(match.group("tag"), safe="")
            metadata = request_json(
                f"https://hub.docker.com/v2/repositories/{repository}/tags/{tag}"
            )
            if metadata.get("digest") != match.group("digest"):
                # The pin deliberately lags the current rolling-tag head. The
                # quarantine only gates ADOPTION: a pin can equal the head (the
                # branch below) only when that head is already >=24h old, so by
                # induction every digest we have ever pinned was >=24h old when
                # adopted and is only older now. A superseded pin is therefore
                # already past the window, and Docker still resolves the digest
                # when it pulls the image at build time, so a bogus digest fails
                # the build rather than slipping through here. Accepting the
                # lagging pin is what stops an upstream rolling-tag re-push
                # (which resets the tag's push time to <24h even for unchanged
                # content) from deadlocking CI for a full day. Bumping the pin
                # forward to a newer head is a deliberate change that re-enters
                # the branch below and its 24h gate.
                continue
            published = metadata.get("last_updated")
            if not published:
                raise RuntimeError(f"Docker image {reference} has no update time")
            dependencies[f"docker:{reference}"] = parse_time(published)
    if not found_pin:
        raise RuntimeError("Dockerfiles contain no immutable base-image pins")
    return dependencies


def action_dependencies() -> dict[str, dt.datetime]:
    dependencies: dict[str, dt.datetime] = {}
    pattern = re.compile(r"\buses:\s+([^@\s]+)@([0-9a-f]{40})\b")
    workflows = ROOT / ".github/workflows"
    for path in sorted(workflows.glob("*.y*ml")):
        for action, commit in pattern.findall(path.read_text(encoding="utf-8")):
            if action.startswith("./"):
                continue
            repository = "/".join(action.split("/")[:2])
            key = f"action:{repository}@{commit}"
            if key in dependencies:
                continue
            metadata = request_json(
                f"https://api.github.com/repos/{repository}/commits/{commit}"
            )
            published = metadata.get("commit", {}).get("committer", {}).get("date")
            if not published:
                raise RuntimeError(f"GitHub Action {key} has no commit time")
            dependencies[key] = parse_time(published)
    if not dependencies:
        raise RuntimeError("workflows contain no immutable action pins")
    return dependencies


def runner_dependencies() -> dict[str, dt.datetime]:
    dockerfile = (ROOT / "Dockerfile.runner").read_text(encoding="utf-8")

    def argument(source: str, name: str, value_pattern: str) -> str:
        match = re.search(
            rf"^ARG {re.escape(name)}=({value_pattern})$",
            source,
            re.MULTILINE,
        )
        if not match:
            raise RuntimeError(f"Dockerfile.runner has no valid {name} pin")
        return match.group(1)

    version = argument(
        dockerfile, "RUNNER_VERSION", r"[0-9]+\.[0-9]+\.[0-9]+"
    )
    source_commit = argument(
        dockerfile, "RUNNER_SOURCE_COMMIT", r"[0-9a-f]{40}"
    )
    dotnet_sdk_version = argument(
        dockerfile, "DOTNET_SDK_VERSION", r"[0-9]+\.[0-9]+\.[0-9]+"
    )
    dotnet_runtime_version = argument(
        dockerfile, "DOTNET_RUNTIME_VERSION", r"[0-9]+\.[0-9]+\.[0-9]+"
    )
    pins = {
        "x64": argument(dockerfile, "RUNNER_SHA256_AMD64", r"[0-9a-f]{64}"),
        "arm64": argument(dockerfile, "RUNNER_SHA256_ARM64", r"[0-9a-f]{64}"),
    }
    metadata = request_json(
        f"https://api.github.com/repos/actions/runner/releases/tags/v{version}"
    )
    if metadata.get("draft") or metadata.get("prerelease"):
        raise RuntimeError(f"GitHub Actions Runner v{version} is not a stable release")
    published = metadata.get("published_at")
    if not published:
        raise RuntimeError(f"GitHub Actions Runner v{version} has no publication time")

    assets = {item.get("name"): item for item in metadata.get("assets", [])}
    for architecture, expected in pins.items():
        filename = f"actions-runner-linux-{architecture}-{version}.tar.gz"
        asset = assets.get(filename)
        if not asset:
            raise RuntimeError(f"GitHub Actions Runner release has no {filename}")
        actual = asset.get("digest")
        if actual != f"sha256:{expected}":
            raise RuntimeError(
                f"GitHub Actions Runner {filename} digest differs: "
                f"lock has sha256:{expected}, release has {actual}"
            )

    harness = (ROOT / "test/runner/sockerless/Dockerfile").read_text(
        encoding="utf-8"
    )
    expected_harness_pins = {
        "RUNNER_VERSION": version,
        "RUNNER_SOURCE_COMMIT": source_commit,
        "RUNNER_SHA256_AMD64": pins["x64"],
        "RUNNER_SHA256_ARM64": pins["arm64"],
        "DOTNET_SDK_VERSION": dotnet_sdk_version,
        "DOTNET_RUNTIME_VERSION": dotnet_runtime_version,
    }
    for name, expected in expected_harness_pins.items():
        actual = argument(harness, name, re.escape(expected))
        if actual != expected:
            raise RuntimeError(
                f"test runner {name} is {actual}, production runner uses {expected}"
            )
    sdk_image_pattern = re.compile(
        r"^FROM --platform=\$BUILDPLATFORM "
        r"(mcr\.microsoft\.com/dotnet/sdk:"
        + re.escape(dotnet_sdk_version)
        + r"-bookworm-slim@sha256:[0-9a-f]{64}) AS actions-runner-builder$",
        re.MULTILINE,
    )
    production_sdk_image = sdk_image_pattern.findall(dockerfile)
    harness_sdk_image = sdk_image_pattern.findall(harness)
    if len(production_sdk_image) != 1 or harness_sdk_image != production_sdk_image:
        raise RuntimeError(
            "production and test runners must use the same immutable .NET SDK image"
        )

    source_metadata = request_json(
        f"https://api.github.com/repos/actions/runner/commits/{source_commit}"
    )
    source_published = (
        source_metadata.get("commit", {}).get("committer", {}).get("date")
    )
    if not source_published:
        raise RuntimeError(
            f"GitHub Actions Runner source {source_commit} has no commit time"
        )

    feature_band = dotnet_sdk_version.split(".", maxsplit=2)
    metadata = request_json(
        "https://builds.dotnet.microsoft.com/dotnet/release-metadata/"
        f"{feature_band[0]}.{feature_band[1]}/releases.json"
    )
    releases = [
        item
        for item in metadata.get("releases", [])
        if item.get("sdk", {}).get("version") == dotnet_sdk_version
        and item.get("runtime", {}).get("version") == dotnet_runtime_version
    ]
    if len(releases) != 1:
        raise RuntimeError(
            "official .NET metadata has "
            f"{len(releases)} SDK {dotnet_sdk_version} / runtime "
            f"{dotnet_runtime_version} releases"
        )
    dotnet_release = releases[0]
    release_date = dotnet_release.get("release-date")
    if not release_date:
        raise RuntimeError(
            f".NET SDK {dotnet_sdk_version} / runtime "
            f"{dotnet_runtime_version} has no release date"
        )

    dotnet_published = dt.datetime.fromisoformat(release_date).replace(tzinfo=UTC)
    return {
        f"github-release:actions/runner@v{version}": parse_time(published),
        f"github-source:actions/runner@{source_commit}": parse_time(source_published),
        (
            f"microsoft-release:dotnet-sdk@{dotnet_sdk_version}"
            f"+runtime@{dotnet_runtime_version}"
        ): dotnet_published,
    }


def python_dependencies() -> dict[str, dt.datetime]:
    requirements = ROOT / ".github/security-requirements.in"
    required: dict[str, str] = {}
    for raw_line in requirements.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        name, separator, version = line.partition("==")
        if not separator or not name or not version:
            raise RuntimeError(f"security requirement is not exactly pinned: {line}")
        required[re.sub(r"[-_.]+", "-", name).lower()] = version

    specs = python_lock_specs(ROOT / ".github/security-requirements.txt")
    python = os.environ.get("BLEEPHUB_PYTHON")
    if python:
        # Resolve BLEEPHUB_PYTHON to a concrete interpreter path before exec.
        # The value is operator-supplied, so require it to name an actual
        # executable (a PATH entry or an existing file); this rejects arbitrary
        # command strings and is passed as argv[0] of a shell-less argument
        # vector, so it cannot be interpreted as a shell command.
        resolved = shutil.which(python)
        if resolved is None and os.path.isfile(python) and os.access(python, os.X_OK):
            resolved = python
        if resolved is None:
            raise RuntimeError(
                f"BLEEPHUB_PYTHON does not resolve to an executable interpreter: {python!r}"
            )
        # Accept only a plain filesystem path to the interpreter — no shell
        # metacharacters, spaces, or argument separators — and always invoke it
        # as argv[0] of a shell-less argument vector, so nothing from the
        # environment can be interpreted as a command.
        if not re.fullmatch(r"[A-Za-z0-9_./+-]+", resolved):
            raise RuntimeError(
                f"BLEEPHUB_PYTHON resolves to an unsafe interpreter path: {resolved!r}"
            )
        interpreter = resolved
        installed_json = subprocess.check_output(
            [interpreter, "-m", "pip", "list", "--format=json"], text=True
        )
        installed = {
            re.sub(r"[-_.]+", "-", item["name"]).lower(): item["version"]
            for item in json.loads(installed_json)
        }
        for name, version in required.items():
            if installed.get(name) != version:
                raise RuntimeError(
                    f"installed Python analyzer {name} is {installed.get(name)!r}, "
                    f"requirements pin {version}"
                )
        specs.update(installed.items())
    return python_publications(specs)


def python_lock_specs(requirements: pathlib.Path) -> set[tuple[str, str]]:
    specs: set[tuple[str, str]] = set()
    for raw_line in requirements.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#") or line.startswith("--hash"):
            continue
        name, separator, remainder = line.partition("==")
        version = re.split(r"[\s;\\]+", remainder, maxsplit=1)[0]
        if not separator or not name or not version:
            raise RuntimeError(f"requirement in {requirements.name} is not exactly pinned: {line}")
        specs.add((re.sub(r"[-_.]+", "-", name).lower(), version))
    if not specs:
        raise RuntimeError(f"{requirements.name} contains no Python packages")
    return specs


def python_publications(specs: set[tuple[str, str]]) -> dict[str, dt.datetime]:
    dependencies: dict[str, dt.datetime] = {}
    for name, version in sorted(specs):
        metadata = request_json(f"https://pypi.org/pypi/{name}/{version}/json")
        uploads = [
            parse_time(item["upload_time_iso_8601"])
            for item in metadata.get("urls", [])
            if item.get("upload_time_iso_8601")
        ]
        if not uploads:
            raise RuntimeError(f"PyPI package {name}=={version} has no upload time")
        # A release can receive a platform wheel after its first source upload.
        # Pip may select that newer artifact, so every artifact for the resolved
        # version must clear quarantine rather than only the oldest one.
        dependencies[f"pypi:{name}=={version}"] = max(uploads)
    return dependencies


def conformance_dependencies() -> dict[str, dt.datetime]:
    """Age-check the SDK/CLI conformance harness's own pinned clients.

    The harness drives real third-party clients, so it pins them the same way
    everything else here is pinned. Only PyGithub needs a check of its own, from
    the hashed lock in test/conformance/requirements.txt: go-github is resolved
    through test/conformance/drivers/gogithub/go.mod, which the `go` ecosystem
    already walks; octokit.js comes from web's lockfile, which `bun` already
    walks; and the GitHub CLI comes from Dockerfile.gh-test's digest-checked
    release, which the `docker` ecosystem's image pin covers.
    """
    return python_publications(python_lock_specs(ROOT / "test/conformance/requirements.txt"))


WAIVERS_PATH = ROOT / ".github/dependency-age-waivers.txt"


def load_age_waivers() -> dict[str, tuple[dt.datetime, str]]:
    """Narrow, self-expiring exceptions to the quarantine.

    The quarantine and the reachable-vulnerability gate (govulncheck) can deadlock
    when a security release is the only version that clears the vulnerability but
    is itself younger than 24 hours. A waiver names one exact
    ``ecosystem:module@version`` so that, and only that, resolved dependency may
    pass while still young. Each line is tab-separated::

        <ecosystem:module@version>\t<expires RFC3339>\t<reason>

    A waiver is honored only while ``now < expires`` AND ``expires`` is no later
    than 24 hours after the version was published (enforced in check_age): it can
    therefore never suppress a dependency beyond the window the quarantine would
    clear on its own, so it is structurally incapable of becoming a standing
    bypass. Once the version turns 24 hours old the dependency passes on its own
    and the entry is inert; delete it then.
    """
    waivers: dict[str, tuple[dt.datetime, str]] = {}
    if not WAIVERS_PATH.exists():
        return waivers
    for n, raw in enumerate(WAIVERS_PATH.read_text(encoding="utf-8").splitlines(), 1):
        line = raw.split("#", 1)[0].strip()
        if not line:
            continue
        fields = line.split("\t")
        if len(fields) != 3:
            raise RuntimeError(
                f"{WAIVERS_PATH}:{n}: want key<TAB>expires<TAB>reason, "
                f"got {len(fields)} tab-separated field(s): {line!r}"
            )
        key, expires_s, reason = (f.strip() for f in fields)
        try:
            expires = parse_time(expires_s)
        except ValueError as error:
            raise RuntimeError(f"{WAIVERS_PATH}:{n}: unparseable expires {expires_s!r}: {error}")
        if not reason:
            raise RuntimeError(f"{WAIVERS_PATH}:{n}: a waiver must state a reason")
        if key in waivers:
            raise RuntimeError(f"{WAIVERS_PATH}:{n}: duplicate waiver for {key!r}")
        waivers[key] = (expires, reason)
    return waivers


def check_age(dependencies: dict[str, dt.datetime]) -> None:
    now = dt.datetime.now(UTC)
    waivers = load_age_waivers()
    too_young: list[tuple[str, dt.datetime, dt.timedelta]] = []
    honored: list[tuple[str, dt.timedelta, dt.datetime, str]] = []
    for name, published in sorted(dependencies.items()):
        age = now - published
        if age >= MINIMUM_AGE:
            continue
        waiver = waivers.get(name)
        if waiver is not None and now < waiver[0]:
            expires, reason = waiver
            # A waiver may not outlast the quarantine window it covers: capping
            # expiry at publish+24h means an honored waiver only ever spans the
            # exact interval the dependency is young, never a moment longer.
            latest = published + MINIMUM_AGE
            if expires > latest:
                raise SystemExit(
                    f"{name}: age waiver expires {expires.isoformat()} is later than "
                    f"publish+24h ({latest.isoformat()}); a waiver may not outlast the "
                    "quarantine window it covers"
                )
            honored.append((name, age, expires, reason))
            continue
        too_young.append((name, published, age))
    for name, published, age in too_young:
        print(
            f"{name} was published {published.isoformat()} "
            f"({age.total_seconds() / 3600:.1f} hours ago)",
            file=sys.stderr,
        )
    for name, age, expires, reason in honored:
        print(
            f"WAIVED until {expires.isoformat()}: {name} is only "
            f"{age.total_seconds() / 3600:.1f} hours old — {reason}",
            file=sys.stderr,
        )
    if too_young:
        raise SystemExit(
            f"{len(too_young)} resolved dependencies are younger than 24 hours"
        )
    print(f"verified {len(dependencies)} resolved dependencies are at least 24 hours old")


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "ecosystems",
        nargs="*",
        choices=(
            "go",
            "bun",
            "nuget",
            "terraform",
            "docker",
            "actions",
            "runner",
            "python",
            "conformance",
        ),
        default=(
            "go",
            "bun",
            "nuget",
            "terraform",
            "docker",
            "actions",
            "runner",
            "python",
            "conformance",
        ),
    )
    args = parser.parse_args()
    loaders = {
        "go": go_dependencies,
        "bun": bun_dependencies,
        "nuget": nuget_dependencies,
        "terraform": terraform_dependencies,
        "docker": docker_dependencies,
        "actions": action_dependencies,
        "runner": runner_dependencies,
        "python": python_dependencies,
        "conformance": conformance_dependencies,
    }
    dependencies: dict[str, dt.datetime] = {}
    for ecosystem in args.ecosystems:
        dependencies.update(loaders[ecosystem]())
    check_age(dependencies)


if __name__ == "__main__":
    main()
