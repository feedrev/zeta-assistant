#!/usr/bin/env python3
"""Сборка MCP и локального marketplace без сетевых загрузок."""

import argparse
import json
import os
from pathlib import Path, PureWindowsPath
import shutil
import subprocess
import sys
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parent.parent
DIST = ROOT / "dist"
PLATFORMS = {
    "windows-amd64": ("windows", "amd64", "zeta-mcp.exe"),
    "linux-amd64": ("linux", "amd64", "zeta-mcp"),
    "darwin-amd64": ("darwin", "amd64", "zeta-mcp"),
    "darwin-arm64": ("darwin", "arm64", "zeta-mcp"),
}


def output_paths(platform):
    package = DIST / ("zeta-assistant-" + platform)
    return package, package.with_suffix(".zip")


def checked_path(path):
    if not path.resolve().is_relative_to(ROOT):
        raise ValueError(f"Путь выходит за пределы проекта: {path}")
    for part in (path, *path.parents):
        if part == ROOT:
            break
        if part.is_symlink():
            raise ValueError(f"Симлинк недопустим: {part}")
    return path


def remove_output(path):
    checked_path(path)
    if path.is_dir():
        shutil.rmtree(path)
    elif path.exists():
        path.unlink()


def copy_file(source, destination):
    checked_path(source)
    checked_path(destination)
    if not source.is_file():
        raise ValueError(f"Ожидался обычный файл: {source}")
    destination.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(source, destination)


def copy_skill(destination):
    source = ROOT / "plugins" / "zeta-assistant" / "skills" / "zeta-assistant"
    checked_path(source)
    copy_file(source / "SKILL.md", destination / "SKILL.md")
    references = source / "references"
    checked_path(references)
    if not references.is_dir():
        raise ValueError("Отсутствует каталог references")
    for path in sorted(source.rglob("*")):
        checked_path(path)
        relative = path.relative_to(source)
        if relative == Path("SKILL.md"):
            continue
        # В текущем Skill поставляются только инструкции и Markdown-справки.
        if relative.parts[0] != "references":
            raise ValueError(f"Непредусмотренный ресурс Skill: {relative}")
        target = destination / relative
        if path.is_dir():
            target.mkdir(parents=True, exist_ok=True)
        elif path.is_file() and path.suffix == ".md":
            copy_file(path, target)
        else:
            raise ValueError(f"Неподдерживаемый ресурс Skill: {relative}")
    if not (destination / "references" / "wiremock.md").is_file():
        raise ValueError("Отсутствует справка references/wiremock.md")


def relative_directory(base, value, boundary):
    if not isinstance(value, str) or Path(value).is_absolute() or PureWindowsPath(value).drive:
        raise ValueError(f"Ожидался относительный путь: {value!r}")
    result = (base / value).resolve()
    if not result.is_relative_to(boundary.resolve()):
        raise ValueError(f"Путь marketplace выходит за пределы пакета: {value}")
    return result


def validate_manifests(stage, plugin):
    marketplace = json.loads((stage / "marketplace.json").read_text(encoding="utf-8"))
    manifest = json.loads((plugin / ".zcode-plugin" / "plugin.json").read_text(encoding="utf-8"))
    mcp = json.loads((plugin / ".mcp.json").read_text(encoding="utf-8"))
    if not all(isinstance(value, dict) for value in (marketplace, manifest, mcp)):
        raise ValueError("Manifest и MCP-конфигурация должны быть JSON-объектами")
    entries = marketplace.get("plugins")
    if not isinstance(entries, list) or len(entries) != 1 or not isinstance(entries[0], dict):
        raise ValueError("Пакет должен объявлять только плагин zeta-assistant")
    entry = entries[0]
    base = relative_directory(stage, marketplace.get("pluginRoot", "."), stage)
    resolved = relative_directory(base, entry.get("source"), stage)
    if resolved != plugin.resolve():
        raise ValueError("source с учётом pluginRoot не указывает на упакованный plugins/zeta-assistant")
    if entry.get("name") != "zeta-assistant" or manifest.get("name") != "zeta-assistant":
        raise ValueError("Имя плагина должно быть zeta-assistant")
    if entry.get("version") != manifest.get("version"):
        raise ValueError("Версии marketplace и плагина различаются")
    if not isinstance(mcp.get("mcpServers"), dict):
        raise ValueError("В .mcp.json отсутствует объект mcpServers")


def configure_mcp(plugin, binary_name):
    path = checked_path(plugin / ".mcp.json")
    config = json.loads(path.read_text(encoding="utf-8"))
    servers = config.get("mcpServers") if isinstance(config, dict) else None
    server = servers.get("zeta-assistant") if isinstance(servers, dict) else None
    if not isinstance(server, dict):
        raise ValueError("В .mcp.json отсутствует сервер zeta-assistant")
    server["command"] = "${ZCODE_PLUGIN_ROOT}/bin/" + binary_name
    path.write_text(json.dumps(config, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def build(go, platform, binary):
    goos, goarch, _ = PLATFORMS[platform]
    checked_path(binary)
    binary.parent.mkdir(parents=True, exist_ok=True)
    environment = dict(os.environ, GOPROXY="off", GOTOOLCHAIN="local", CGO_ENABLED="0",
                       GOOS=goos, GOARCH=goarch)
    subprocess.run([go, "build", "-mod=readonly", "-o", str(binary), "./cmd/zeta-mcp"],
                   cwd=ROOT, env=environment, check=True)
    checked_path(binary)
    if not binary.is_file():
        raise ValueError("Go не создал исполняемый файл")
    if goos != "windows":
        binary.chmod(0o755)


def package(go, platform):
    legacy_package, archive_path = output_paths(platform)
    binary_name = PLATFORMS[platform][2]
    unix = PLATFORMS[platform][0] != "windows"
    checked_path(DIST)
    DIST.mkdir(parents=True, exist_ok=True)
    # Старый готовый пакет не должен пережить неудачную попытку новой упаковки.
    for path in (legacy_package, archive_path):
        checked_path(path)
    remove_output(legacy_package)
    remove_output(archive_path)
    try:
        with tempfile.TemporaryDirectory(prefix=".zeta-package-", dir=DIST) as temporary:
            temporary = Path(temporary)
            stage = temporary / legacy_package.name
            plugin = stage / "plugins" / "zeta-assistant"
            copy_file(ROOT / "marketplace.json", stage / "marketplace.json")
            source_plugin = ROOT / "plugins" / "zeta-assistant"
            copy_file(source_plugin / ".zcode-plugin" / "plugin.json",
                      plugin / ".zcode-plugin" / "plugin.json")
            copy_file(source_plugin / ".mcp.json", plugin / ".mcp.json")
            configure_mcp(plugin, binary_name)
            copy_skill(plugin / "skills" / "zeta-assistant")
            validate_manifests(stage, plugin)
            executable = plugin / "bin" / binary_name
            build(go, platform, executable)
            archive = temporary / archive_path.name
            with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as output:
                for path in sorted(stage.rglob("*")):
                    checked_path(path)
                    relative = path.relative_to(stage).as_posix()
                    if unix and path == executable:
                        info = zipfile.ZipInfo.from_file(path, relative)
                        info.create_system = 3
                        info.external_attr = 0o100755 << 16
                        output.writestr(info, path.read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
                    else:
                        output.write(path, relative)
            with zipfile.ZipFile(archive) as result:
                if result.testzip() is not None:
                    raise ValueError("ZIP не прошёл проверку целостности")
            archive.replace(archive_path)
    except BaseException:
        remove_output(archive_path)
        raise
    print(f"Готов {archive_path.relative_to(ROOT)}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("package", "clean"))
    parser.add_argument("--go", default="go")
    parser.add_argument("--platform", choices=PLATFORMS)
    arguments = parser.parse_args()
    if arguments.command == "package" and arguments.platform is None:
        parser.error("--platform is required for package")
    if arguments.command == "package":
        package(arguments.go, arguments.platform)
    else:
        outputs = [path for platform in PLATFORMS for path in output_paths(platform)]
        for output in outputs:
            checked_path(output)
        for output in outputs:
            remove_output(output)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"Ошибка: {error}", file=sys.stderr)
        sys.exit(1)
