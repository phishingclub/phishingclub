<script>
	import '../app.css';
	import '$lib/portal/portal.css';
	import { onMount } from 'svelte';
	import { page, navigating } from '$app/stores';
	import { goto } from '$app/navigation';
	import Toast from '$lib/components/Toast.svelte';
	import Loader from '$lib/components/Loader.svelte';
	import { setNavigationLoading } from '$lib/store/loading';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalBranding, loadPortalBranding } from '$lib/portal/branding.js';
	import { applyAccent } from '$lib/portal/color.js';
	import {
		theme,
		modeDark,
		modeLight,
		getModeFromLocalStorage,
		getOSPreferredMode,
		setupOSThemeListener
	} from '$lib/theme.js';
	import { portalSession, loadPortalSession, clearPortalSession } from '$lib/portal/session.js';
	import PortalHeader from '$lib/components/portal/PortalHeader.svelte';
	import PortalUnavailable from '$lib/components/portal/PortalUnavailable.svelte';

	let { children } = $props();

	$effect.pre(() => {
		setNavigationLoading(!!$navigating);
	});

	const isLogin = $derived($page.route.id === '/login');
	// the sign in page uses the login color, every page after it the portal color
	$effect.pre(() => {
		applyAccent(isLogin ? $portalBranding.accentColor : $portalBranding.portalColor);
	});
	const unavailable = $derived(
		$portalBranding.status === 'unavailable' || $portalSession.status === 'unavailable'
	);

	// every page but login needs a session; a missing one goes to login
	let checking = false;
	const ensureSession = async () => {
		if (checking || $portalSession.status === 'signedIn') return;
		checking = true;
		try {
			const status = await loadPortalSession();
			if (status === 'signedOut' && $page.route.id !== '/login') {
				goto('/login/', { replaceState: true });
			}
		} finally {
			checking = false;
		}
	};
	// an error waits for the retry button, so a failing server is not polled
	$effect.pre(() => {
		if (!isLogin && ['loading', 'signedOut'].includes($portalSession.status)) {
			ensureSession();
		}
	});

	const logout = async () => {
		try {
			await portalApi.session.logout();
		} catch (e) {
			console.error('failed to sign out', e);
		}
		// the shared login host answers the global branding again once signed out
		if ($portalBranding.sharedHost) {
			await loadPortalBranding({ reload: true });
		}
		clearPortalSession();
		goto('/login/', { replaceState: true });
	};

	onMount(() => {
		loadPortalBranding();
		// light or dark as picked with the toggle in this browser, else the
		// browser setting, which is followed until a pick is stored.
		// portal-theme-init.js has already set the class before render.
		const stored = getModeFromLocalStorage();
		theme.set(stored === modeDark || stored === modeLight ? stored : getOSPreferredMode());
		setupOSThemeListener();
	});
</script>

<Loader />
<Toast />
{#if unavailable}
	<PortalUnavailable />
{:else if isLogin}
	{@render children?.()}
{:else if $portalSession.status === 'error'}
	<PortalUnavailable onRetry={ensureSession} />
{:else if $portalSession.status === 'signedIn'}
	<a
		href="#portal-content"
		class="sr-only focus:not-sr-only focus:fixed focus:left-4 focus:top-4 focus:z-50 focus:rounded-md focus:bg-white focus:px-4 focus:py-2 focus:font-semibold focus:text-slate-900 focus:shadow-lg focus:outline-none focus:ring-2 focus:ring-[color:var(--portal-link)]"
		>Skip to content</a
	>
	<div class="min-h-screen flex flex-col bg-white dark:bg-gray-900 transition-colors duration-200">
		<PortalHeader onLogout={logout} />
		<div
			id="portal-content"
			tabindex="-1"
			class="flex-1 w-full max-w-screen-2xl mx-auto px-4 lg:px-10 pt-6 pb-10 min-w-0 focus:outline-none"
		>
			{@render children?.()}
		</div>
	</div>
{/if}
