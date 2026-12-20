#!/bin/sh
# Fresh Portainer install on diskless Alpine. No partitions or block devices are formatted.
set -eu
umask 077
die() { echo "$*" >&2; exit 1; }
. "$(dirname "$0")/settings.sh"
need_settings host
usb=/media/usb
dest=$usb/portainer-usb
svc=/etc/init.d/portainer-usb
image=portainer/portainer-ce:lts
[ "$(id -u)" = 0 ] || die 'Run with doas sh.'
[ -f /etc/alpine-release ] || die 'Requires Alpine.'
awk '$2=="/media/usb" && $3=="vfat" {ok=1} END{exit !ok}' /proc/mounts || die 'Expected mounted FAT boot USB at /media/usb.'
[ -f "$ARCHIVE" ] || die "Expected boot archive $ARCHIVE missing."
[ ! -e "$svc" ] && [ ! -e "$dest" ] || die 'Existing installation or incomplete setup found. Inspect it before proceeding.'
[ "$(df -Pk "$usb" | awk 'END{print $4}')" -gt 2097152 ] || die 'Keep at least 2 GiB free before installing.'
docker info >/dev/null || die 'Start Docker first.'
if docker container inspect portainer >/dev/null 2>&1 || docker volume inspect portainer_data >/dev/null 2>&1; then
    die 'Existing Portainer container or volume found. No changes made. Migrate its data first.'
fi
if netstat -lnt | grep -q ':9443[[:space:]]'; then die 'Port 9443 already in use.'; fi
umask 022
apk add e2fsprogs
umask 077
command -v mkfs.ext4 >/dev/null || die 'Missing mkfs.ext4.'
docker pull "$image"
mount -o remount,rw "$usb"
mkdir "$dest"
# Only format a new, regular image file inside the newly created directory.
dd if=/dev/zero of="$dest/data.ext4" bs=1M count=512
[ -f "$dest/data.ext4" ] || die 'Expected a regular file.'
mkfs.ext4 -q -F -m 0 -E nodiscard "$dest/data.ext4"
docker image save "$image" > "$dest/portainer.tar"
(cd "$dest" && sha256sum portainer.tar > portainer.sha256)
sync
cat > "$svc" <<'SERVICE'
#!/sbin/openrc-run
description="Portainer CE restored from valkyrie boot USB"
store=/media/usb/portainer-usb
target=/mnt/portainer-usb
img=portainer/portainer-ce:lts

depend() {
    need localmount docker
    after networking
}
mounted_here() {
    awk '$2=="/mnt/portainer-usb" && $3=="ext4" {ok=1} END{exit !ok}' /proc/mounts
}
start() {
    local i=0
    [ -f "$store/data.ext4" ] && [ -s "$store/portainer.tar" ] || return 1
    while ! docker info >/dev/null 2>&1; do
        i=$((i+1))
        [ "$i" -lt 45 ] || return 1
        sleep 1
    done
    if ! docker image inspect "$img" >/dev/null 2>&1; then
        (cd "$store" && sha256sum -c portainer.sha256) || return 1
        docker image load -i "$store/portainer.tar" || return 1
    fi
    mount -o remount,rw /media/usb || return 1
    mkdir -p "$target" || return 1
    if ! mounted_here; then
        mount -t ext4 -o loop,nodev,nosuid "$store/data.ext4" "$target" || return 1
    fi
    mounted_here || return 1
    mkdir -p "$target/data" || return 1
    chmod 700 "$target/data" || return 1
    if docker container inspect portainer >/dev/null 2>&1; then
        [ "$(docker inspect -f '{{index .Config.Labels "valkyrie.usb"}}' portainer)" = yes ] || return 1
        docker start portainer || return 1
    else
        docker run -d --name portainer --label valkyrie.usb=yes \
            --restart unless-stopped --pull never -p 9443:9443 \
            --log-opt max-size=5m --log-opt max-file=2 \
            --mount type=bind,source=/var/run/docker.sock,target=/var/run/docker.sock \
            --mount "type=bind,source=$target/data,target=/data" "$img" || return 1
    fi
    sleep 3
    [ "$(docker inspect -f '{{.State.Status}}' portainer)" = running ]
}
stop() {
    if docker container inspect portainer >/dev/null 2>&1; then
        [ "$(docker inspect -f '{{index .Config.Labels "valkyrie.usb"}}' portainer)" = yes ] || return 1
        docker stop -t 30 portainer || return 1
    fi
    sync
    if mounted_here; then umount "$target" || return 1; fi
    return 0
}
SERVICE
chmod 755 "$svc"
umask 022
rc-update add cgroups boot
rc-update add containerd default
rc-update add docker default
rc-update add portainer-usb default
lbu include "$svc"
lbu include /etc/runlevels/default/portainer-usb
apk cache sync
lbu commit
sync
saved=$(tar -tzf "$ARCHIVE" | sed 's|^\./||;s|^/||')
for path in "$svc" /etc/runlevels/default/portainer-usb; do
    echo "$saved" | grep -Fxq "${path#/}" || die "Missing from boot archive: $path. Check lbu before reboot."
done
rc-service portainer-usb start
docker ps --filter name=portainer
echo "Open https://$FQDN:9443 now. For the private setup token run doas docker logs portainer"
