#!/bin/sh
# Fixed local SSH target and fixed system username. Disable SSH escape commands,
# forwarded credentials and local/remote forwarding.
exec /usr/bin/ssh -F /dev/null -tt -e none \
    -o BatchMode=no -o PubkeyAuthentication=no \
    -o PreferredAuthentications=password,keyboard-interactive \
    -o IdentityAgent=none -o ForwardAgent=no -o ForwardX11=no \
    -o ClearAllForwardings=yes -o PermitLocalCommand=no \
    -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 \
    -o UserKnownHostsFile=/etc/valkyrie-terminal/known_hosts \
    -o GlobalKnownHostsFile=/dev/null -o NumberOfPasswordPrompts=3 \
    bubun@127.0.0.1
