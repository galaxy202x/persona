# GitHub

GitHub in Persona: the inbox, the knowledge base's archive of your PRs and issues, the assistant's GitHub tools, a page of what needs you on GitHub, and a card on Overview that sums it up.

- [Extension guide and configuration](../../docs/extensions/github.md)
- [Compare checks with the current target branch](../../docs/extensions/github.md#compare-pull-request-checks)
- [Check pull request file and line counts against the current base](../../docs/extensions/github.md#check-the-scope-of-a-pull-request)
- [Count your pull requests and check commit authorship](../../docs/extensions/github.md#count-my-contributions-to-one-repository)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

The extension data directory keeps the Inbox snapshot in `inbox.json` and message cursors in `message-cursors.json`. Cursor records are scoped to the verified GitHub account and expire after eight days without being observed. Hosts that supply a data directory migrate legacy cursors from the sealed sign-in store after verifying the account. Hosts without a data directory keep using the sealed store for cursors.

## Repository provider

The manifest declares the `repository_providers` point for `github.com`, `www.github.com`, `api.github.com` and `ssh.github.com` with the `pr_status` capability, in the exact shape the hub's GitHub handoff accepts: this keeps the extension's login trust through the built-in-to-package handoff and adds the hosts to the permission digest, so the owner is asked once to agree. The hub still reads addresses on these reserved hosts with its built-in GitHub rules; the declaration is the package's identity and host agreement, not a new network path.
