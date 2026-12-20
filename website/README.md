# proxmox-mcp website

The site at [mcp.mattoddie.dev/proxmox](https://mcp.mattoddie.dev/proxmox/): a hand-built landing page at `/proxmox/` and the documentation at `/proxmox/docs/`, built with [Astro](https://astro.build) and [Starlight](https://starlight.astro.build).

```sh
cd website
npm ci
npm run dev       # http://localhost:4321
npm run build     # static site in dist/
```

## How it fits together

| Path | What it is |
|---|---|
| `src/pages/index.astro` | The landing page (HTML, CSS and a little JS, no framework) |
| `src/lib/tools.ts` | Reads tool and toolset counts (read, write, delete and exec) from `../docs/tools.md` at build time |
| `scripts/sync-docs.mjs` | Copies `../docs/*.md`, `CONTRIBUTING.md`, `CHANGELOG.md` and `SECURITY.md` into Starlight, runs before every `dev` and `build` |
| `scripts/prune-sitemap.mjs` | Runs after the build and leaves the contributor pages listed in `NOINDEX` (`site.config.mjs`) out of the sitemap. `sync-docs.mjs` marks the same pages noindex |
| `site.config.mjs` | Where the site is published: the hub's address and the `/proxmox` path |
| `astro.config.mjs` | Starlight config: sidebar, logo, social links |
| `src/styles/docs.css` | Brand colours for the docs theme |
| `src/pages/llms.txt.ts`, `src/pages/llms-full.txt.ts` | [`/llms.txt`](https://llmstxt.org) and `/llms-full.txt` for AI assistants, built from the same docs (shared code in `src/lib/llms.ts`). Add new docs pages to `ORDER` there, matching the sidebar |
| `public/og.png` | Social preview image, rendered from `scripts/og.html` |

**Don't edit docs here.** The Markdown in the repository's `docs/` folder is the source, and `src/content/docs/` is generated and not committed. Edit `docs/*.md`, and the change appears on GitHub and on the site. The logo comes from `docs/assets/logo.svg` too.

If a page that the sidebar expects is missing, `sync-docs` prints a warning and the page drops out of the sidebar, so the build still succeeds.

To change the social preview, edit `scripts/og.html`, screenshot it at 1200×630, and save the result as `public/og.png`. For example, with headless Chromium:

```sh
chromium --headless --disable-gpu --hide-scrollbars --window-size=1200,630 \
  --screenshot="$PWD/public/og.png" "file://$PWD/scripts/og.html"
```

## Deployment

The site is served at `mcp.mattoddie.dev/proxmox/`. The hub ([mattoddie/mcp](https://github.com/mattoddie/mcp)) owns that hostname and proxies `/proxmox/*` to this Pages project at `proxmox-mcp.pages.dev`, dropping the `/proxmox` prefix. So the built files sit at the root of `dist/`, and every link carries the prefix: Astro adds it from `base` (use `import.meta.env.BASE_URL` in pages, never a bare `/`), and `scripts/sync-docs.mjs` adds it to links between docs. The old address, `proxmox-mcp.mattoddie.dev`, redirects to the new one.

Cloudflare Pages builds the site from this folder on every push. Pushes to `main` deploy to production, and pull requests get a preview URL. It only rebuilds when `website/`, `docs/`, `CHANGELOG.md`, `CONTRIBUTING.md` or `SECURITY.md` changes, because the site publishes those root files too.

| Setting | Value |
|---|---|
| Root directory | `website` |
| Build command | `npm run build` |
| Output directory | `dist` |
| Node version | `NODE_VERSION=24` |
| Build watch paths | Include `website/*`, `docs/*`, `CHANGELOG.md`, `CONTRIBUTING.md` and `SECURITY.md` |
| Served at | `mcp.mattoddie.dev/proxmox/`, through the hub's proxy |
