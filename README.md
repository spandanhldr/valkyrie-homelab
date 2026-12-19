# Valkyrie homelab

Private monorepo for spandanhldr/valkyrie-homelab, branch master.
Use this setup in place of the earlier standalone installer. No Docker or SSD is needed to run the homepage. The local launcher stays installed separately from downloaded code.

## 1. Publish once from Windows

Extract the ZIP, open PowerShell inside the folder containing this README, and use Git and GitHub CLI. If needed install them with winget install --id Git.Git -e and winget install --id GitHub.cli -e and reopen PowerShell. Configure your Git name and email first if this is your first commit on this PC.

```powershell
gh auth login
gh auth setup-git
gh api user --jq .login
git init -b master
git add .
git status --short
git commit -m "Add Valkyrie homepage and Alpine deployment"
gh repo create spandanhldr/valkyrie-homelab --private --source=. --remote=origin --push
gh repo view --json visibility,defaultBranchRef
gh run list --workflow homepage.yml
```

Use the spandanhldr account and select HTTPS for Git. If this repo name is taken, stop and edit the two references in alpine/host.py and alpine/setup.sh before publishing under another name. Verify PRIVATE and master. Ensure Actions is enabled and repository policy permits the publish job's contents write permission. Wait for Homepage to pass. A green result means GitHub published a tested tree. Only the server log confirms it went live.

## 2. Connect valkyrie once

Transfer only the trusted alpine folder from that extracted repo using PowerShell. Use an unused target directory.

```powershell
scp -O -r .\alpine bubun@valkyrie.local:/tmp/valkyrie-setup
ssh bubun@valkyrie.local
```

On Alpine, review the scripts and run the first command. Leave this session open. The installer assumes the existing Alpine diskless setup with /media/usb/valkyrie.apkovl.tar.gz and APK community repository. The ssh client needs outbound TCP 22 to github.com. No inbound port forwarding is needed.

```sh
doas sh /tmp/valkyrie-setup/setup.sh
```

Copy the printed public line starting ssh-ed25519 to https://github.com/spandanhldr/valkyrie-homelab/settings/keys under Add deploy key. Name it valkyrie-readonly. Leave Allow write access unchecked. Do not share the private file. The server pins GitHub's ED25519 host key. If it changes, compare against GitHub's published fingerprints before any replacement. Do not reboot between these two commands.

```sh
doas sh /tmp/valkyrie-setup/setup.sh enable
doas tail -f /var/log/valkyrie-home.log
```

Wait for Saved on USB and open http://valkyrie.local or http://192.168.1.100 if the address is unchanged. Ctrl+C exits tail only. Verify after a reboot with doas rc-service valkyrie-home status and check the log for Healthy homepage. If GitHub is offline the last saved version works. The USB must remain mounted. If another process owns port 80, the installer stops. It refuses to replace an older standalone installation.

## 3. Deploy changes

Edit homepage/config.json to change the title, links and excluded ports. The default dashboard port is 80. Keep it at 80. Remove a visible service by adding its port to exclude_ports. An active service removed only from links may be rediscovered. The default file is version controlled. A local override is optional and replaces the entire Git configuration. To use one, copy /run/valkyrie-home/app/config.json to /etc/valkyrie-host/local.json on the server, restart valkyrie-home once, then edit that local file for hot reloads. Run doas lbu commit after edits to persist them. Remove the override and restart to return to Git management.

```powershell
git add homepage
git commit -m "Update homepage"
git push origin master
```

The workflow runs on homepage changes, workflow changes, and manual dispatch on master. The test job has no repository write permission. The publish job writes deploy/homepage with only the tested homepage tree. Do not edit that branch manually. A push to any other folder alone does not redeploy the homepage. Add independent workflows for future projects. The alpine folder contains trusted local infrastructure and is deliberately updated manually. Runtime dependency changes in requirements.txt require corresponding Alpine APK updates on the server. Waitress 3.0.2 source and license are included. The launcher stays on port 80, passes the bound socket to valhome, and supplies local Docker names without putting valhome in the docker group.

The local launcher checks about every two minutes. A deployment briefly restarts the web process, checks / and /api/services/, then saves the working release to /media/usb/valkyrie-home/current.zip alongside previous.zip. Discovery cache is saved there when changed. If the health check fails, it tries the prior release and skips that bad SHA until service restart or a new commit. To roll back a healthy but unwanted change, revert the commit on master and push. To pause pulls immediately, run doas touch /etc/valkyrie-host/paused. Remove that marker to resume. Run doas lbu commit to persist the pause or resume across reboots. To disable startup, stop valkyrie-home, remove it from the default runlevel and lbu include list for that runlevel link, then commit. Revoke the deploy key in GitHub if retiring the server.

## Local access and security

Only use this unauthenticated HTTP dashboard on a trusted LAN. Private IPv4 and loopback clients are accepted. Do not publish it to the internet. Status indicates a local HTTP response, including authentication errors. Existing LAN firewall settings still apply. GitHub does not connect to the mini PC or receive SSH credentials for your server. A read-only deploy key grants read access to this whole repository. Keep secrets, private keys, database files, and backups out of Git. Restrict write access to the repository and protect both branches where available. Anyone able to publish to deploy/homepage can change the app that runs as valhome. This is a dedicated account, not a VM or sandbox.

The USB stays writable for cached releases. Alpine's lbu commit saves all pending system changes and the read-only GitHub private key in the existing boot archive. Treat that USB and archive as sensitive. FAT volumes can be readable to other local users. Use only on your trusted single-admin server. Remove the deploy key from GitHub if the drive or a backup goes missing. Keep backups of the boot USB. The installer does not format disks or change Portainer.

## Troubleshooting

- Check doas tail -n 60 /var/log/valkyrie-home.log and doas rc-service valkyrie-home status.
- If the first deploy key step finishes but enable cannot fetch, verify the public key is saved, the first workflow is green, and deploy/homepage exists. Rerun the enable command.
- A failure of GitHub access does not overwrite cached releases. Once connected again, the next poll retries.
- Tests in homepage run with python -m unittest -v after installing requirements.txt. GitHub-hosted Actions use your account's private Actions allowance.
