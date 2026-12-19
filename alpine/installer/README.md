# Valkyrie Docker installer

The installer is a separate trusted local service on HTTPS port 9444. The homepage
running as valhome has no password or Docker socket access.

Run setup.sh on Valkyrie as root from a personally reviewed repository checkout.
The setup uses the existing host certificate when present and installs a dedicated
PAM service for the local bubun account. It removes the former installer token.
The OpenRC service, certificate and PAM configuration are saved using lbu.
Review the certificate fingerprint before sending the Alpine password.
Never expose port 9444 to the Internet. A trusted Compose file can control the host.

Every installation requires the current bubun password. The password is sent
over HTTPS to PAM and is neither saved on USB nor included in logs. The browser
receives a temporary in-memory token for reading progress only.

## Project storage

- RAM: /run/valkyrie-install/<project>, lost on reboot.
- USB: /media/usb/valkyrie-stacks/<project>, requiring the mounted writable boot USB.
  FAT does not provide Linux file permissions and may expose Compose files to
  local users. Use SSD for sensitive configuration and data requiring POSIX permissions.
- SSD: /mnt/ssd/valkyrie-stacks/<project>, requiring a writable root-owned mounted
  ext4, xfs or btrfs filesystem. Setup will never format or partition a drive.

Relative bind mounts resolve under the selected project directory.
Absolute paths and external/named Docker volumes are left unchanged. In diskless
Alpine, the default Docker images and named volumes are in RAM. For data that
must persist, use bind mounts on suitable persistent storage. The installer does
not move Docker's data root or migrate existing projects.

Choose Start after reboot for projects on USB or SSD to save an automatic restore
marker after a successful installation. Restore runs after Docker and local
mounts and may need access to registries to pull missing images. Projects stored
on a missing drive are skipped; the installer will never fall back to writing
into the RAM-backed mountpoint. A failed configuration validation leaves the
last saved configuration unchanged. A valid update may change existing containers
and can fail after partially starting services; there is no automatic rollback.
Only self-contained Compose YAML files are uploaded.
