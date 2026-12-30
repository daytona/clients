**macOS desktop resolution** — Choose 1280×800 (default), 1600×900 or 1920×1080
when creating a sandbox. Set `desktop.resolution` in Python or TypeScript,
`Desktop.Resolution` in Go, or `--desktop-resolution 1920x1080` on
`daytona sandbox create-macos`. An explicit size requires the reservation's
`desktop_resolution` feature. Omit the option for 1280×800 on any Mac.
