# 04 · Docker installer and project storage

[Home](../README.md) · [Previous: Homepage](03-homepage-cicd.md) · [Next: Operations](05-operations.md)

The **[complete Docker installer README](../alpine/installer/README.md)** is the authoritative step-by-step installation and usage guide. It contains both the existing-server and fresh-server procedures, with copyable commands, expected outputs, storage setup, examples and recovery instructions. The guide is maintained alongside the installer source to avoid divergent instructions.

## 1. Install or update the service

- [Prerequisites](../alpine/installer/README.md#1-prerequisites)
- [Install or update directly from an existing Valkyrie SSH session](../alpine/installer/README.md#2-install-or-update-from-the-existing-server)
- [Alternative installation from your development computer](../alpine/installer/README.md#3-alternative-installation-from-your-computer)
- [Verify the service, boot archive and HTTPS certificate](../alpine/installer/README.md#4-verify-and-open-the-interface)

## 2. Choose a storage destination

Follow [the storage setup guide](../alpine/installer/README.md#6-choose-and-prepare-storage) to understand what survives reboot and how to enable USB or SSD.

### Make an existing SSD available

See [the SSD mount instructions](../alpine/installer/README.md#63-make-an-existing-ssd-available). The installer never partitions or formats an SSD.

## 3. Install your first Compose project

Follow the [disposable RAM-backed Nginx example](../alpine/installer/README.md#5-install-your-first-docker-application) with exact form values, a complete YAML file and verification commands.

## 4. Persistent example and reboot restore

Follow [the persistent Nginx example](../alpine/installer/README.md#7-create-a-persistent-application-and-test-reboot-restore) to create a real bind-mounted website, verify the saved data and restore marker, and check recovery after reboot.

## 5. Authentication and maintenance

See [project maintenance](../alpine/installer/README.md#8-update-stop-or-restore-projects), [progress and password behavior](../alpine/installer/README.md#9-understand-progress-and-authentication), [troubleshooting](../alpine/installer/README.md#10-troubleshooting), and [file layout](../alpine/installer/README.md#11-file-layout-and-maintenance).

## 6. Terminal, reboot and power-off

Follow [host controls](../alpine/installer/README.md#12-host-controls-terminal-reboot-and-power-off) for the one-time update of existing servers, existing TLS certificate fingerprint, shared console PAM login, confirmation dialogs and safe verification. See [reconnectable tmux sessions](../alpine/installer/README.md#reconnectable-shell-sessions-with-tmux) for preserving commands when the browser disconnects.

## 7. Integrated HTTPS dashboard

Use [secure integrated dashboard setup and verification](../alpine/installer/README.md#13-secure-integrated-dashboard) to enable the docked session-authenticated terminal and in-page Docker installer. The one-time reviewed installer update and certificate verification are required on existing servers.
