# Repository maintenance

- Treat the root README and the linked docs/ guides as a maintained beginner-friendly wiki. Update the relevant component README, wiki guide and root README whenever a code or configuration change affects installation, usage, dependencies, configuration, security, ports, storage, startup, deployment, troubleshooting or recovery.
- Include the execution location (client or server), prerequisites, literal copyable commands, expected verification results, and important reboot/persistence behavior. Identify defaults and machine-specific settings. Keep the README navigation accurate. Where a component README is the authoritative hands-on guide, link to it from the wiki instead of maintaining two divergent sets of commands. Make the component README usable on its own, with exact steps for new and existing installations.
- Document new projects under projects/ with independent deployment workflows and setup instructions.
- Preserve the separation between the unprivileged homepage and trusted local host/installer services. Never automatically execute root infrastructure from the homepage release branch.
- Never commit secrets, user passwords, private deploy keys, runtime data or backups. Use examples and describe where the operator obtains private values.
- Use safeguards for disk and USB operations. Do not provide commands that erase a real disk without a clearly scoped separate procedure and explicit identification of the target.
- Verify code and documented commands where possible. State when tests are simulated and when a live Alpine reboot or hardware check remains necessary.
