# Experimental eUICC profile download (Linux / ML307A)

This is a standalone experimental integration with [lpac](https://github.com/estkme-group/lpac), not the production broker or a Go implementation. It downloads an eSIM profile to a compatible eUICC; it does **not** enable it, delete an existing profile, turn on a cellular data session, or change routes. A previous prototype with the same ML307A AT compatibility changes successfully downloaded a profile on real hardware. The checked-in wrapper and build script have not yet been tested end-to-end with a fresh activation on hardware.

Downloading a profile can consume a one-time activation code, and may incur network costs. Obtain authorization before running. Do not retry after a timeout or failed download without first inspecting the eUICC: the profile may already have been installed. Enabling, disabling or deleting a profile is a separate, potentially irreversible action; deleting a profile may make its plan unrecoverable. Never delete an existing profile before verifying a replacement.

## Build

Install development prerequisites (`git`, C compiler, CMake, pkg-config, libcurl development headers and curl-config, and their dependencies). Build into a **new** absolute directory, e.g.:

```sh
sh tools/esim/build-lpac.sh "$HOME/.local/usb4g-lpac"
```

The script fetches lpac at a fixed Git commit and applies `lpac.patch`. Review both the upstream source and the patch before use. lpac's upstream AT backend is deprecated and has limited error handling; the patch accepts ML307A's unprefixed CCHO response, bounds AT waits, supports secret input on stdin, and binds HTTP requests to a specified interface. No lpac source or binary is bundled. License: see upstream lpac's LICENSES and REUSE metadata.

Supply a **verified** PEM bundle containing the GSMA RSP CI roots that trust the specific SM-DP+ server, e.g. the bundle linked in [lpac's documentation](https://github.com/estkme-group/lpac/blob/2b8cfbcd2cd1c42e6ca05997706bd7eabbebaf4d/docs/ENVVARS.md). Obtain and verify it independently; certificate and hostname validation is mandatory. The wrapper will not turn off TLS verification or follow an HTTP URL. The chosen interface must have working DNS and routes to the SM-DP+ server. HTTPS requests bind to that interface and do not use proxies; DNS resolution may follow the host's DNS configuration.

## Download

Stop other AT owners (broker, SMS, data watchdog, ModemManager) and ensure no concurrent access for the **entire** operation. This wrapper cannot enforce exclusive access against all programs. Do not stop production services without a maintenance plan. Radio state and modem network setup are managed separately.

Place either the complete `LPA:1$hostname$matching-id` string or the matching ID alone in a regular file owned by the running user. Set `chmod 600` on it. Do not include Markdown links, spaces, `http://`, confirmation codes, or quotes. Keep activation codes out of shell history and Git. The wrapper sends the matching ID over stdin, not in process arguments or logs; privileged processes and the running user may still inspect process memory or the file.

```sh
python3 tools/esim/usb4g-esim.py \
  --lpac-prefix "$HOME/.local/usb4g-lpac" \
  --device /dev/serial/by-id/YOUR-AT-PORT \
  --activation-file "$HOME/activation.txt" \
  --trust-store "$HOME/gsma-ci.pem" \
  --interface eth0
# Add --server dp.example.com if the file contains only a matching ID.
```

After success, use the eUICC provider's supported profile manager to inspect and, if desired, enable the new profile. Some removable cards offer an STK menu. Do not assume the download enabled it or that cellular data works. lpac also supports `profile list` and explicit profile operations; these expose sensitive identifiers and can modify or delete profiles, so consult upstream documentation and confirm each operation. The wrapper deliberately exposes no delete or automatic switch.

Tests: `python3 -m unittest discover -s tools/esim -p 'test_*.py'` (offline fake subprocess tests). These do not establish hardware compatibility, provisioning availability, or network success.
