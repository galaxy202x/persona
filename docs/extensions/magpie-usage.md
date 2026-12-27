# Show Magpie allowances in the sidebar

Choose where Persona should read usage.

- **On the same computer as the Persona manager**, leave the remote address blank.
  The default local address needs no quota key.
- **On another computer**, save the remote HTTPS address first, then add a dedicated
  read-only Magpie quota key. A remote address takes precedence over the local one.

If an account is missing, check whether its provider reports periodic allowance windows.
An empty inclusion list allows all providers, but exclusions still win.
To replace account names with aliases, turn on **Hide account names (anonymous mode)**.

## Match a provider name

Magpie can name a provider in a way Persona does not recognize, such as `my-remote/claude` for a remote gateway.
Add a row under **Provider mappings (optional)** with that exact identifier and the Persona provider to show, such as
`claude`. Persona server build `202612081410` or later is required.

- Only an exact match applies, including letter case. Every other provider keeps its current name.
- Two Magpie providers shown under one name remain separate accounts.
- Inclusion and exclusion lists use the name from before the mapping (`my-remote-claude` in this example).
- If a Magpie provider has more than one row, the last one applies.

## Windows without a current reading

After a window resets, Magpie may not have read it again yet. Persona leaves that window out instead of showing 0% used.
If no window has a current reading, the account stays listed with **Subscription usage unavailable**.

[Settings](../../extensions/magpie-usage/persona-extension.json) · [Provider filtering and remote access tests](../../extensions/magpie-usage/main_test.go) · [Mapping and unread window tests](../../extensions/magpie-usage/mapping_test.go)
