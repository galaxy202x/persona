# Run Persona Link on a HarmonyOS PC

Use this guide to run Agents on an arm64 HarmonyOS or OpenHarmony PC from HiShell.
The PC connects to an existing Persona server. You do not need to open a port on the PC.

## Prepare HiShell

1. Enable **Developer options** in Settings and allow **Extensions from outside AppGallery**.
2. Open HiShell and set up HarmonyBrew for your user account.
3. Install the signing tool and herdr, which keeps Agent terminal sessions running.

```sh
brew install ohos-selfsign herdr
```

## Install and pair

In Persona, open **Machines › Add Computer**. Use the installer URL from the Linux command
in place of `<site>/install.sh` below. Use a release whose installer supports HarmonyOS.

```sh
curl -fsSL '<site>/install.sh' | sh -s -- --node
```

When prompted, choose the option to connect to the hub and paste the pairing link.
Keep the link private. The [Link install command](link.md#install-the-node-service)
with `--node --pair '<pairing link>'` also supplies the link directly.

On HarmonyOS, the installer maps `aarch64` to `arm64`, downloads the statically linked
Linux arm64 binaries, checks the release checksums and automatically signs the unpacked
programs locally. If signing fails, check that HiShell can find the signing tool and
rerun the installer. Keep checksum verification enabled.

## Keep the PC connected

HiShell has no systemd user service to start or restart these processes. Once the
installer has copied the programs and paired Link, start the resident node in HiShell.

```sh
~/.persona/bin/persona-node node --attach
```

In a second HiShell session, run Link in the foreground.

```sh
~/.persona/bin/persona-link run
```

Keep both sessions open. If either process exits, start it again. After a restart,
run both commands again. You do not need a new pairing link for each start.

When the PC appears in **Machines**, verify its identity and choose **This is my computer**.
In another HiShell session, check the connection.

```sh
~/.persona/bin/persona-link status
```

Check both the connection to the hub and the local node. If Link is connected but the
node is offline, check the first session for a startup error.

## Socket location and sandbox limits

The home directory can be on `hmdfs`, which cannot bind Unix domain sockets. When the
default socket would be on `hmdfs`, Persona prefers a writable local directory in HiShell
and falls back to a private temporary directory. Only the default socket moves. An
explicit socket path always takes precedence, even if binding there fails. If you see
`bind: operation not permitted`, check whether you set a path on `hmdfs`. Remove the
override or choose a private directory on a local file system.

Linux namespace and Landlock isolation are unavailable in HiShell. Local signing lets
a program run but does not isolate it. Keep permission checks and approval prompts
enabled. Run only trusted work here. If a task requires either sandbox, use a computer
that provides it instead of disabling the requirement.
