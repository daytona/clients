# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

from __future__ import annotations

import json
import os
import sys
import tempfile

import pytest

from daytona.common.errors import DaytonaError
from daytona.common.image import SUPPORTED_PYTHON_SERIES, Image

needs_symlinks = pytest.mark.skipif(
    sys.platform == "win32", reason="creating symlinks needs extra privileges on Windows"
)


class TestImageBase:
    def test_base_image(self):
        img = Image.base("python:3.12-slim")
        assert img.dockerfile() == "FROM python:3.12-slim\n"

    def test_base_with_tag(self):
        img = Image.base("ubuntu:22.04")
        assert "FROM ubuntu:22.04" in img.dockerfile()


class TestImageDebianSlim:
    def test_default_version(self):
        img = Image.debian_slim()
        df = img.dockerfile()
        assert "FROM python:" in df
        assert "slim-bookworm" in df
        assert "apt-get update" in df
        assert "gcc" in df
        assert "pip install --upgrade pip" in df

    def test_specific_version(self):
        img = Image.debian_slim("3.12")
        df = img.dockerfile()
        assert "FROM python:3.12" in df
        assert "slim-bookworm" in df

    def test_unsupported_version(self):
        with pytest.raises(DaytonaError, match="Invalid Python version"):
            Image.debian_slim("2.7")

    def test_invalid_version_format(self):
        with pytest.raises(DaytonaError, match="Invalid Python version"):
            Image.debian_slim("abc")

    def test_all_supported_versions(self):
        for version in SUPPORTED_PYTHON_SERIES:
            img = Image.debian_slim(version)
            assert f"FROM python:{version}" in img.dockerfile()


class TestImagePipInstall:
    def test_single_package(self):
        img = Image.base("python:3.12").pip_install("requests")
        assert "RUN python -m pip install -- requests" in img.dockerfile()

    def test_options_precede_the_terminator(self):
        img = Image.base("python:3.12").pip_install("requests", index_url="https://pypi.example.com/simple")
        assert "RUN python -m pip install --index-url https://pypi.example.com/simple -- requests" in img.dockerfile()

    def test_dash_leading_package_stays_a_requirement(self):
        img = Image.base("python:3.12").pip_install("--extra-index-url=https://elsewhere.invalid/simple", "requests")
        line = next(ln for ln in img.dockerfile().splitlines() if ln.startswith("RUN python -m pip install"))
        assert line.startswith("RUN python -m pip install -- ")
        assert line.index(" -- ") < line.index("--extra-index-url")

    def test_multiple_packages(self):
        img = Image.base("python:3.12").pip_install("requests", "pandas")
        df = img.dockerfile()
        assert "pandas" in df
        assert "requests" in df

    def test_list_of_packages(self):
        img = Image.base("python:3.12").pip_install(["numpy", "scipy"])
        df = img.dockerfile()
        assert "numpy" in df
        assert "scipy" in df

    def test_empty_packages(self):
        img = Image.base("python:3.12")
        original_df = img.dockerfile()
        img.pip_install()
        assert img.dockerfile() == original_df

    def test_with_index_url(self):
        img = Image.base("python:3.12").pip_install("private-pkg", index_url="https://my-pypi.example.com/simple")
        assert "--index-url" in img.dockerfile()

    def test_with_extra_index_urls(self):
        img = Image.base("python:3.12").pip_install("pkg", extra_index_urls=["https://extra1.example.com/simple"])
        assert "--extra-index-url" in img.dockerfile()

    def test_with_find_links(self):
        img = Image.base("python:3.12").pip_install("pkg", find_links=["https://download.example.com/wheels"])
        assert "--find-links" in img.dockerfile()

    def test_with_pre(self):
        img = Image.base("python:3.12").pip_install("pkg", pre=True)
        assert "--pre" in img.dockerfile()

    def test_with_extra_options(self):
        img = Image.base("python:3.12").pip_install("pkg", extra_options="--no-deps")
        assert "--no-deps" in img.dockerfile()


class TestImagePipInstallFromRequirements:
    def test_from_requirements(self):
        with tempfile.NamedTemporaryFile(mode="w", suffix=".txt", delete=False) as f:
            f.write("requests==2.31.0\npandas>=1.5.0\n")
            f.flush()
            try:
                img = Image.base("python:3.12").pip_install_from_requirements(f.name)
                df = img.dockerfile()
                assert "COPY" in df
                assert "pip install -r" in df
            finally:
                os.unlink(f.name)

    def test_nonexistent_requirements(self):
        with pytest.raises(DaytonaError, match="does not exist"):
            Image.base("python:3.12").pip_install_from_requirements("/nonexistent/requirements.txt")


class TestImageRunCommands:
    def test_single_command(self):
        img = Image.base("ubuntu:22.04").run_commands("apt-get update")
        assert "RUN apt-get update" in img.dockerfile()

    def test_multiple_commands(self):
        img = Image.base("ubuntu:22.04").run_commands(
            "apt-get update",
            "apt-get install -y curl",
        )
        df = img.dockerfile()
        assert "RUN apt-get update" in df
        assert "RUN apt-get install -y curl" in df

    def test_list_command(self):
        img = Image.base("ubuntu:22.04").run_commands(["bash", "-c", "echo hello"])
        df = img.dockerfile()
        assert "RUN" in df
        assert "bash" in df

    def test_list_command_shell_quoting(self):
        img = Image.base("ubuntu:22.04").run_commands(
            ["sh", "-c", 'say "hi"'],
            ["sh", "-c", "say 'hi'"],
            ["echo", "$HOME"],
            ["echo", "a\\b"],
            ["echo", ""],
        )
        lines = [line for line in img.dockerfile().splitlines() if line.startswith("RUN ")]
        assert lines[0] == 'RUN "sh" "-c" "say \\"hi\\""'
        assert lines[1] == 'RUN "sh" "-c" "say \'hi\'"'
        assert lines[2] == 'RUN "echo" "$HOME"'
        assert lines[3] == 'RUN "echo" "a\\b"'
        assert lines[4] == 'RUN "echo" ""'


class TestImageEnv:
    def test_set_env_vars(self):
        img = Image.base("python:3.12").env({"MY_VAR": "my_value", "DEBUG": "1"})
        df = img.dockerfile()
        assert "ENV MY_VAR=" in df
        assert "ENV DEBUG=" in df


class TestImageWorkdir:
    def test_set_workdir(self):
        img = Image.base("python:3.12").workdir("/home/daytona")
        assert "WORKDIR" in img.dockerfile()
        assert "/home/daytona" in img.dockerfile()


class TestImageEntrypoint:
    def test_set_entrypoint(self):
        img = Image.base("python:3.12").entrypoint(["/bin/bash"])
        assert 'ENTRYPOINT ["/bin/bash"]' in img.dockerfile()

    def test_multiple_args(self):
        img = Image.base("python:3.12").entrypoint(["python", "-u", "app.py"])
        df = img.dockerfile()
        assert "ENTRYPOINT" in df
        assert "python" in df
        assert "app.py" in df

    def test_json_encoding(self):
        img = Image.base("python:3.12").entrypoint(["python", 'print("hi")', "a\\b", ""])
        payload = img.dockerfile().split("ENTRYPOINT ", 1)[1].strip()
        assert json.loads(payload) == ["python", 'print("hi")', "a\\b", ""]
        assert payload == '["python", "print(\\"hi\\")", "a\\\\b", ""]'


class TestImageCmd:
    def test_set_cmd(self):
        img = Image.base("python:3.12").cmd(["/bin/bash"])
        assert 'CMD ["/bin/bash"]' in img.dockerfile()

    def test_multiple_args(self):
        img = Image.base("python:3.12").cmd(["python", "main.py"])
        df = img.dockerfile()
        assert "CMD" in df
        assert "python" in df

    def test_json_encoding(self):
        img = Image.base("python:3.12").cmd(["python", 'print("hi")', "a\\b", ""])
        payload = img.dockerfile().split("CMD ", 1)[1].strip()
        assert json.loads(payload) == ["python", 'print("hi")', "a\\b", ""]
        assert payload == '["python", "print(\\"hi\\")", "a\\\\b", ""]'

    def test_keeps_hand_escaped_quotes(self):
        img = Image.base("python:3.12").cmd(["python", "-c", 'print(\\"hi\\")', "café", "a && b"])
        line = next(item for item in img.dockerfile().splitlines() if item.startswith("CMD "))
        assert line == 'CMD ["python", "-c", "print(\\"hi\\")", "café", "a && b"]'
        assert json.loads(line.removeprefix("CMD ")) == ["python", "-c", 'print("hi")', "café", "a && b"]


class TestImageFromDockerfile:
    def test_from_dockerfile(self):
        with tempfile.NamedTemporaryFile(mode="w", suffix="Dockerfile", delete=False) as f:
            f.write("FROM python:3.12\nRUN pip install flask\n")
            f.flush()
            try:
                img = Image.from_dockerfile(f.name)
                df = img.dockerfile()
                assert "FROM python:3.12" in df
                assert "pip install flask" in df
            finally:
                os.unlink(f.name)

    def test_from_dockerfile_applies_dockerignore_to_context(self, tmp_path):
        (tmp_path / ".venv/bin").mkdir(parents=True)
        (tmp_path / ".venv/bin/python3").write_text("host interpreter")
        (tmp_path / "app.py").write_text("print('hello')")
        (tmp_path / ".dockerignore").write_text(".venv/\n")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY . /app\n")

        img = Image.from_dockerfile(dockerfile)

        assert img._context_list[0].dockerignore_path == str(tmp_path / ".dockerignore")

    def test_from_dockerfile_prefers_dockerfile_specific_dockerignore(self, tmp_path):
        (tmp_path / ".dockerignore").write_text(".venv\n")
        (tmp_path / "app.Dockerfile.dockerignore").write_text("*.log\n")
        dockerfile = tmp_path / "app.Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY . /app\n")

        img = Image.from_dockerfile(dockerfile)

        assert img._context_list[0].dockerignore_path == str(tmp_path / "app.Dockerfile.dockerignore")

    def test_dockerfile_commands_apply_context_dir_dockerignore(self, tmp_path):
        (tmp_path / "app.py").write_text("print('hello')")

        with_context = Image.base("python:3.12").dockerfile_commands(["COPY app.py /app/"], context_dir=tmp_path)
        without_context = Image.base("python:3.12").add_local_file(tmp_path / "app.py", "/app/app.py")

        assert with_context._context_list[0].dockerignore_path == str(tmp_path / ".dockerignore")
        assert without_context._context_list[0].dockerignore_path is None

    def test_missing_dockerfile_raises(self):
        with pytest.raises(DaytonaError, match="does not exist"):
            Image.from_dockerfile("/nonexistent/Dockerfile")

    def test_from_dockerfile_parses_json_array_copy(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        (tmp_path / "dir with space").mkdir()
        (tmp_path / "dir with space" / "b.txt").write_text("b")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text('FROM python:3.12\nCOPY ["a.txt", "dir with space/b.txt", "/app/"]\n')

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt", "dir with space/b.txt"]

    def test_from_dockerfile_joins_backslash_continued_copy(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        (tmp_path / "b.txt").write_text("b")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY a.txt \\\n    b.txt \\\n    /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt", "b.txt"]

    def test_from_dockerfile_skips_copy_it_cannot_parse(self, tmp_path):
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text('FROM python:3.12\nCOPY "unterminated /app/\n')

        img = Image.from_dockerfile(dockerfile)

        assert img._context_list == []

    def test_from_dockerfile_ignores_comment_lines_inside_continued_copy(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY a.txt \\\n    # a comment inside the instruction\n    /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_from_dockerfile_ignores_blank_lines_inside_continued_copy(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY a.txt \\\n\n    /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_from_dockerfile_does_not_continue_comment_ending_with_backslash(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\n# see C:\\\nCOPY a.txt /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_from_dockerfile_keeps_sources_after_boolean_copy_flag(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY --link a.txt /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_from_dockerfile_parses_json_array_copy_after_flags(self, tmp_path):
        (tmp_path / "a.txt").write_text("a")
        dockerfile = tmp_path / "Dockerfile"
        dockerfile.write_text('FROM python:3.12\nCOPY --chown=1000:1000 --link ["a.txt", "/app/"]\n')

        img = Image.from_dockerfile(dockerfile)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_from_dockerfile_reads_a_source_outside_the_context_by_default(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (tmp_path / "secret.txt").write_text("credential")
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY ../secret.txt /app/\n")

        img = Image.from_dockerfile(dockerfile)

        assert [os.path.realpath(c.source_path) for c in img._context_list] == [
            os.path.realpath(tmp_path / "secret.txt")
        ]

    def test_from_dockerfile_rejects_a_parent_traversal_source_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (tmp_path / "secret.txt").write_text("credential")
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY ../secret.txt /app/\n")

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.from_dockerfile(dockerfile, strict_context=True)

    def test_from_dockerfile_rejects_an_absolute_source_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY /nonexistent/secret.txt /app/\n")

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.from_dockerfile(dockerfile, strict_context=True)

    def test_from_dockerfile_rejects_an_escaping_source_when_strict_even_if_absent(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY ../nope.txt /app/\n")

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.from_dockerfile(dockerfile, strict_context=True)

    def test_from_dockerfile_rejects_windows_style_sources_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        dockerfile = context / "Dockerfile"

        # Quoting preserves the backslash; unquoted the COPY parser consumes it
        for source in ('"..\\secret.txt"', '"\\foo"', '"C:\\x"', '"..\\..\\x"'):
            dockerfile.write_text(f"FROM python:3.12\nCOPY {source} /app/\n")

            with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
                Image.from_dockerfile(dockerfile, strict_context=True)

    @needs_symlinks
    def test_from_dockerfile_rejects_a_source_reached_through_a_symlinked_directory_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        outside = tmp_path / "outside"
        outside.mkdir()
        (outside / "secret.txt").write_text("credential")
        (context / "dirlink").symlink_to(outside)
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY dirlink/secret.txt /app/\n")

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.from_dockerfile(dockerfile, strict_context=True)

    @needs_symlinks
    @pytest.mark.parametrize("absolute_target", [False, True])
    def test_from_dockerfile_rejects_a_dockerfile_linked_outside_its_directory_when_strict(
        self, tmp_path, absolute_target
    ):
        context = tmp_path / "repo"
        context.mkdir()
        outside = tmp_path / "outside.txt"
        outside.write_text("FROM python:3.12\n")
        dockerfile = context / "Dockerfile"
        dockerfile.symlink_to(outside if absolute_target else os.path.join(os.pardir, "outside.txt"))

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.from_dockerfile(dockerfile, strict_context=True)

    @needs_symlinks
    def test_from_dockerfile_reads_a_dockerfile_linked_outside_its_directory_by_default(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        outside = tmp_path / "outside.txt"
        outside.write_text("FROM python:3.12\n")
        dockerfile = context / "Dockerfile"
        dockerfile.symlink_to(outside)

        img = Image.from_dockerfile(dockerfile)

        assert img.dockerfile() == "FROM python:3.12\n"

    @needs_symlinks
    def test_from_dockerfile_allows_a_dockerfile_linked_inside_its_directory_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (context / "build.Dockerfile").write_text("FROM python:3.12\n")
        dockerfile = context / "Dockerfile"
        dockerfile.symlink_to("build.Dockerfile")

        img = Image.from_dockerfile(dockerfile, strict_context=True)

        assert img.dockerfile() == "FROM python:3.12\n"

    @needs_symlinks
    def test_from_dockerfile_allows_a_dockerfile_in_a_linked_directory_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (context / "Dockerfile").write_text("FROM python:3.12\n")
        (tmp_path / "repo-link").symlink_to(context)

        img = Image.from_dockerfile(tmp_path / "repo-link" / "Dockerfile", strict_context=True)

        assert img.dockerfile() == "FROM python:3.12\n"

    def test_from_dockerfile_allows_a_relative_dockerfile_path_when_strict(self, tmp_path, monkeypatch):
        (tmp_path / "Dockerfile").write_text("FROM python:3.12\n")
        monkeypatch.chdir(tmp_path)

        img = Image.from_dockerfile("Dockerfile", strict_context=True)

        assert img.dockerfile() == "FROM python:3.12\n"

    def test_from_dockerfile_allows_a_source_inside_the_context_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (context / "a.txt").write_text("a")
        dockerfile = context / "Dockerfile"
        dockerfile.write_text("FROM python:3.12\nCOPY a.txt /app/\n")

        img = Image.from_dockerfile(dockerfile, strict_context=True)

        assert [c.archive_path for c in img._context_list] == ["a.txt"]

    def test_dockerfile_commands_requires_a_context_dir_when_strict(self):
        with pytest.raises(DaytonaError, match="strict_context requires context_dir"):
            Image.base("python:3.12").dockerfile_commands(["COPY a.txt /app/"], strict_context=True)

    def test_dockerfile_commands_rejects_an_escaping_source_when_strict(self, tmp_path):
        context = tmp_path / "repo"
        context.mkdir()
        (tmp_path / "secret.txt").write_text("credential")

        with pytest.raises(DaytonaError, match="forbidden path outside the build context"):
            Image.base("python:3.12").dockerfile_commands(
                ["COPY ../secret.txt /app/"], context_dir=str(context), strict_context=True
            )


class TestImageDockerfileCommands:
    def test_add_dockerfile_commands(self):
        img = Image.base("python:3.12").dockerfile_commands(["RUN echo 'Hello, world!'", "EXPOSE 8080"])
        df = img.dockerfile()
        assert "RUN echo 'Hello, world!'" in df
        assert "EXPOSE 8080" in df


class TestImageChaining:
    def test_method_chaining(self):
        img = (
            Image.debian_slim("3.12")
            .pip_install("requests", "flask")
            .env({"APP_ENV": "production"})
            .workdir("/app")
            .run_commands("echo setup done")
        )
        df = img.dockerfile()
        assert "FROM python:" in df
        assert "pip install" in df
        assert "ENV APP_ENV=" in df
        assert "WORKDIR" in df
        assert "RUN echo setup done" in df

    def test_returns_image_instance(self):
        img = Image.base("python:3.12")
        result = img.pip_install("requests")
        assert result is img

        result = img.env({"X": "1"})
        assert result is img

        result = img.workdir("/app")
        assert result is img

        result = img.run_commands("echo hi")
        assert result is img

        result = img.entrypoint(["python"])
        assert result is img

        result = img.cmd(["main.py"])
        assert result is img


class TestImageAddLocal:
    @pytest.mark.parametrize("remote_path", ["/app/files with spaces", '/app/files with "quotes"'])
    @pytest.mark.parametrize("is_directory", [False, True])
    def test_add_local_preserves_copy_paths(self, tmp_path, remote_path, is_directory):
        local_path = tmp_path / "files with spaces"
        archive_path = str(local_path.relative_to(local_path.anchor))
        img = Image.base("python:3.12")
        if is_directory:
            local_path.mkdir()
            img.add_local_dir(local_path, remote_path)
        else:
            local_path.write_text("test content")
            img.add_local_file(local_path, remote_path)

        copy_line = img.dockerfile().splitlines()[-1]
        assert copy_line.startswith("COPY ")
        assert json.loads(copy_line.removeprefix("COPY ")) == [archive_path, remote_path]
        assert img._context_list[0].source_path == str(local_path)
        assert img._context_list[0].archive_path == archive_path

    def test_add_local_file(self):
        with tempfile.NamedTemporaryFile(mode="w", suffix=".txt", delete=False) as f:
            f.write("test content")
            f.flush()
            try:
                img = Image.base("python:3.12").add_local_file(f.name, "/app/config.txt")
                df = img.dockerfile()
                assert "COPY" in df
                assert "/app/config.txt" in df
            finally:
                os.unlink(f.name)

    def test_add_local_dir(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            img = Image.base("python:3.12").add_local_dir(tmpdir, "/app/src")
            df = img.dockerfile()
            assert "COPY" in df
            assert "/app/src" in df

    def test_add_local_file_appends_filename_when_remote_path_is_dir(self):
        with tempfile.NamedTemporaryFile(mode="w", suffix=".txt", delete=False) as f:
            f.write("test content")
            f.flush()
            try:
                img = Image.base("python:3.12").add_local_file(f.name, "/app/")
                assert f"/app/{os.path.basename(f.name)}" in img.dockerfile()
            finally:
                os.unlink(f.name)
