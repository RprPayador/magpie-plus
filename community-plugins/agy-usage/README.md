# AGY Family Usage Plugin

The Antigravity (`agy-usage`) member plugin and its installer have moved to their own standalone open-source repository:

- Repository: <https://github.com/RprPayador/agy-family-usage>
- Releases: <https://github.com/RprPayador/agy-family-usage/releases>

## Quick Install (Windows x64)

```powershell
npx --yes agy-usage-installer
```

Or via PowerShell (no Node.js required):

```powershell
irm https://github.com/RprPayador/agy-family-usage/releases/latest/download/install.ps1 | iex
```

Official releases starting from `0.4.6` embed `panel.html` and ship an Ed25519-signed `manifest.json` verified by the Magpie Plus family service (`internal/family/integrity.go`). Please report bugs or submit improvements via Issues and Pull Requests in [RprPayador/agy-family-usage](https://github.com/RprPayador/agy-family-usage).
