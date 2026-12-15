**Windows directory junctions in Python build contexts** — the Python SDK now
treats a directory junction, and any other Windows reparse point that stands
for another path, as a link when it archives a build context
(`images.build_from_context(<dir>)`, `ImageBuilder.add_local_dir`): it no
longer lists or reads the junction's target, and a kept junction is refused
with `BadRequestError` (`unsupported file type in build context: "<path>"`),
as the Go SDK and the CLI refuse it.
