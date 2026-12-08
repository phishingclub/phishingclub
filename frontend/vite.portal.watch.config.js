import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vite';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

// Dev watch build of the company portal, run by the dev compose service portal
// with PC_APP=portal and `vite build --watch`. After every build the output of
// build-portal is copied into PORTAL_SYNC_DIR, the folder the dev backend
// serves the portal from, so every portal host on the phishing listener shows
// the app with the csp header of its index.html, as in production.

// one version name for every build of this process, read by svelte.config.js
process.env.PC_PORTAL_VERSION ||= `dev-${Date.now()}`;

const buildDir = 'build-portal';
const syncDir = process.env.PORTAL_SYNC_DIR || '';
// tracked in git, never removed
const keep = new Set(['.gitkeep']);

const listFiles = (dir, base = dir) =>
	fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		const p = path.join(dir, e.name);
		return e.isDirectory() ? listFiles(p, base) : [path.relative(base, p)];
	});

// copies the build into the sync folder: every file but index.html first,
// index.html last through a rename so the backend never reads a half written
// index or one that points at files not copied yet, then drops the files the
// new build no longer has
function syncBuild() {
	const files = listFiles(buildDir);
	if (!files.includes('index.html')) {
		console.error('[portal-sync] build has no index.html, nothing copied');
		return;
	}
	for (const f of files) {
		if (f === 'index.html') continue;
		const to = path.join(syncDir, f);
		fs.mkdirSync(path.dirname(to), { recursive: true });
		fs.copyFileSync(path.join(buildDir, f), to);
	}
	const tmp = path.join(syncDir, '.index.html.tmp');
	fs.copyFileSync(path.join(buildDir, 'index.html'), tmp);
	fs.renameSync(tmp, path.join(syncDir, 'index.html'));

	const wanted = new Set(files);
	for (const f of listFiles(syncDir)) {
		if (!wanted.has(f) && !keep.has(f)) fs.rmSync(path.join(syncDir, f), { force: true });
	}
	// empty folders left by removed files
	const pruneDirs = (dir) => {
		for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
			if (!e.isDirectory()) continue;
			const p = path.join(dir, e.name);
			pruneDirs(p);
			if (fs.readdirSync(p).length === 0) fs.rmdirSync(p);
		}
	};
	pruneDirs(syncDir);
	console.log(`[portal-sync] ${files.length} files copied to ${syncDir}`);
}

// the bundle check of the production build, run here as a warning only so a
// hit is seen in the logs without stopping the watch
function checkBundle() {
	const r = spawnSync(process.execPath, ['scripts/check-portal-bundle.js', buildDir], {
		encoding: 'utf8'
	});
	const out = `${r.stdout || ''}${r.stderr || ''}`.trim();
	if (r.status === 0) console.log(`[portal-sync] ${out}`);
	else console.warn(`[portal-sync] WARNING bundle check failed:\n${out}`);
}

// In watch mode Vite starts the next build without waiting for the end of the
// last one, where SvelteKit runs the adapter from the server output. The next
// build waits here until the last one is copied, and the server output is not
// emptied at its start, so the adapter never reads a folder being replaced.
const portalSync = () => {
	let ssr = false;
	let release = () => {};
	let pending = null;
	const wait = (ms) => new Promise((r) => setTimeout(r, ms));
	return [
		{
			name: 'portal-dev-sync-gate',
			apply: 'build',
			configResolved(config) {
				ssr = !!config.build.ssr;
			},
			buildStart: {
				order: 'pre',
				sequential: true,
				async handler() {
					// a failed adapter run never releases, so the wait is capped
					if (pending) await Promise.race([pending, wait(120000)]);
				}
			},
			closeBundle: {
				order: 'pre',
				sequential: true,
				handler() {
					if (!ssr) return;
					pending = new Promise((r) => (release = r));
				}
			}
		},
		{
			name: 'portal-dev-sync',
			apply: 'build',
			// only the build started by the cli has --watch, the client build
			// SvelteKit starts inside it does not. The files SvelteKit writes
			// during a build are left out, or every build would start the next.
			config(config) {
				if (!config.build?.watch) return;
				return {
					build: {
						emptyOutDir: false,
						watch: {
							exclude: ['.svelte-kit-portal/**', 'build-portal/**', 'node_modules/**'],
							// polling follows a path, so a file saved by replacing it
							// (editors with atomic save, git checkout) stays watched;
							// a native watch ends with the replaced file
							chokidar: {
								usePolling: true,
								interval: 500,
								ignored: ['**/.svelte-kit-portal/**', '**/build-portal/**', '**/node_modules/**']
							}
						}
					}
				};
			},
			closeBundle: {
				order: 'post',
				sequential: true,
				handler() {
					// SvelteKit runs the adapter at the end of the server build, the
					// client build inside it ends first and is skipped here
					if (!ssr) return;
					try {
						if (syncDir) {
							try {
								syncBuild();
							} catch (e) {
								console.error(`[portal-sync] copy failed: ${e.message}`);
							}
							checkBundle();
						}
					} finally {
						release();
					}
				}
			}
		}
	];
};

export default defineConfig({
	plugins: [sveltekit(), portalSync()],
	// its own optimizer cache, the admin dev server uses the default one
	cacheDir: 'node_modules/.vite-portal',
	build: {
		sourcemap: false,
		cssMinify: false,
		minify: false,
		assetsInlineLimit: 4096
	}
});
