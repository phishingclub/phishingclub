import adapter from '@sveltejs/adapter-static';

// PC_APP=portal builds the company portal from src/portal-routes. Both apps
// share src/lib. Without it the admin app builds exactly as before.
const isPortal = process.env.PC_APP === 'portal';

/** @type {import('@sveltejs/kit').Config} */
const adminConfig = {
	kit: {
		adapter: adapter({
			// pages: 'build',
			assets: 'build',
			fallback: 'index.html',
			precompress: false,
			strict: true
		}),
		alias: {
			$lib: './src/lib',
			'$lib/*': './src/lib/*'
		},
		// Hash mode lets SvelteKit add the hash of its own inline start script, so
		// the app boots under script-src 'self' with no unsafe-inline. style-src
		// keeps unsafe-inline because Monaco and Svelte inject styles at runtime
		// that can not be hashed. blob: and data: are allowed only where previews
		// and Monaco workers need them, never for script. frame-ancestors and
		// form-action can not be set from a meta tag, so they live in the Go
		// security headers middleware instead.
		csp: {
			mode: 'hash',
			directives: {
				'default-src': ['self'],
				'script-src': ['self'],
				'style-src': ['self', 'unsafe-inline'],
				'img-src': ['self', 'data:', 'blob:'],
				'font-src': ['self', 'data:'],
				'connect-src': ['self'],
				'worker-src': ['self', 'blob:'],
				// previews load from the same origin preview endpoint, not data: or
				// blob: documents, so frame-src only needs self
				'frame-src': ['self'],
				'object-src': ['none'],
				'base-uri': ['self']
			}
		}
	}
};

// The portal has its own routes, template, output and kit folder, so its dev
// server can run next to the admin one on the same mounted folder. Its CSP is
// stricter: no workers, frames only of its own campaign previews (served
// sandboxed with an opaque origin), and data: images only for the TOTP QR.
/** @type {import('@sveltejs/kit').Config} */
const portalConfig = {
	kit: {
		adapter: adapter({
			pages: 'build-portal',
			assets: 'build-portal',
			fallback: 'index.html',
			precompress: false,
			strict: true
		}),
		alias: {
			$lib: './src/lib',
			'$lib/*': './src/lib/*'
		},
		outDir: '.svelte-kit-portal',
		// the dev watch build (vite.portal.watch.config.js) gives all its builds
		// one version name, since the client build SvelteKit starts inside each
		// watch build would otherwise get a new one that the server build and
		// its index.html do not have. Other builds keep the default.
		...(process.env.PC_PORTAL_VERSION ? { version: { name: process.env.PC_PORTAL_VERSION } } : {}),
		// static-portal holds only the fonts, icons and theme script the portal
		// uses, so no admin logo or other admin file is served on a portal host
		files: {
			assets: 'static-portal',
			routes: 'src/portal-routes',
			appTemplate: 'src/portal.html'
		},
		csp: {
			mode: 'hash',
			directives: {
				'default-src': ['self'],
				'script-src': ['self'],
				'style-src': ['self', 'unsafe-inline'],
				'img-src': ['self', 'data:'],
				'font-src': ['self', 'data:'],
				'connect-src': ['self'],
				'worker-src': ['none'],
				'frame-src': ['self'],
				'object-src': ['none'],
				'base-uri': ['self']
			}
		}
	}
};

export default isPortal ? portalConfig : adminConfig;
