<script>
	// The portal header: branding, the menu the policy allows and sign out.
	// No company switcher, no command palette.
	import { page } from '$app/stores';
	import { portalBranding, slotImage, slotDisplay, PORTAL_SLOT } from '$lib/portal/branding.js';
	import { portalSession } from '$lib/portal/session.js';
	import PortalBrandingImage from './PortalBrandingImage.svelte';
	import ThemeToggle from '$lib/components/ThemeToggle.svelte';

	let { onLogout = () => {} } = $props();

	let menuOpen = $state(false);
	let menuButton;

	// Escape closes the phone menu and gives focus back to its button
	const onMenuKey = (e) => {
		if (e.key === 'Escape' && menuOpen) {
			menuOpen = false;
			menuButton?.focus();
		}
	};

	const policy = $derived($portalSession.policy);
	const items = $derived([
		{ href: '/dashboard/', label: 'Dashboard' },
		{ href: '/campaigns/', label: 'Campaigns' },
		...(policy.viewPrograms ? [{ href: '/programs/', label: 'Programs' }] : []),
		...(policy.viewRecipients
			? [
					{ href: '/recipients/', label: 'Recipients' },
					{ href: '/groups/', label: 'Groups' }
				]
			: []),
		{ href: '/account/', label: 'Account' }
	]);
	const path = $derived($page.url.pathname);
	const isActive = $derived((href) => path === href || path.startsWith(href));
	const logo = $derived(slotImage($portalBranding, PORTAL_SLOT.headerLogo));
	const logoDisplay = $derived(slotDisplay($portalBranding, PORTAL_SLOT.headerLogo));
	const userName = $derived($portalSession.user?.name || $portalSession.user?.username || '');
	const companyName = $derived($portalSession.company?.name || '');

	// a page change closes the phone menu
	$effect.pre(() => {
		path;
		menuOpen = false;
	});
</script>

<svelte:window onkeydown={onMenuKey} />

<header
	class="sticky top-0 z-20 bg-white dark:bg-gray-800 border-b border-gray-200 dark:border-gray-700 transition-colors duration-200"
>
	<div class="h-1 w-full" style="background: var(--portal-accent)" aria-hidden="true"></div>
	<div class="flex items-center gap-4 px-4 lg:px-10 h-16">
		<a href="/dashboard/" class="pc-focus flex min-w-0 items-center gap-3 rounded-md">
			{#if logo}
				<!-- the title text next to it names the link, so the logo is decorative -->
				<PortalBrandingImage
					src={logo}
					alt=""
					display={logoDisplay}
					boxClass="h-10 w-28 sm:w-36 shrink-0 rounded"
				/>
			{/if}
			<span class="flex min-w-0 flex-col leading-tight">
				<span class="truncate font-bold text-slate-800 dark:text-white">{$portalBranding.title}</span>
				{#if companyName}
					<span class="truncate text-sm text-slate-500 dark:text-gray-400">{companyName}</span>
				{/if}
			</span>
		</a>

		<nav aria-label="Main" class="hidden lg:flex flex-1 items-stretch justify-center h-full gap-1">
			{#each items as item (item.href)}
				<a
					href={item.href}
					aria-current={isActive(item.href) ? 'page' : undefined}
					class="pc-focus flex items-center px-3 border-b-2 text-sm font-semibold uppercase transition-colors duration-200 {isActive(
						item.href
					)
						? 'portal-link'
						: 'border-transparent text-slate-600 hover:text-slate-900 dark:text-gray-300 dark:hover:text-white'}"
					style={isActive(item.href) ? 'border-color: var(--portal-link)' : ''}
				>
					{item.label}
				</a>
			{/each}
		</nav>

		<div class="ml-auto hidden lg:flex items-center gap-4">
			<span class="portal-theme-toggle"><ThemeToggle /></span>
			{#if userName}
				<span class="max-w-[12rem] truncate text-sm text-slate-600 dark:text-gray-300" title={userName}
					>{userName}</span
				>
			{/if}
			<button
				type="button"
				class="pc-focus rounded-md border border-gray-300 dark:border-gray-500 px-4 py-1.5 text-sm font-semibold uppercase text-slate-700 dark:text-gray-100 hover:bg-gray-100 dark:hover:bg-gray-700 transition-colors duration-200"
				onclick={onLogout}>Sign out</button
			>
		</div>

		<button
			type="button"
			class="pc-focus ml-auto lg:hidden inline-flex h-10 w-10 items-center justify-center rounded-md text-slate-700 dark:text-gray-200 hover:bg-gray-100 dark:hover:bg-gray-700"
			aria-label={menuOpen ? 'Close menu' : 'Open menu'}
			aria-expanded={menuOpen}
			aria-controls="portal-mobile-menu"
			bind:this={menuButton}
			onclick={() => (menuOpen = !menuOpen)}
		>
			<svg class="h-6 w-6" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24" aria-hidden="true">
				{#if menuOpen}
					<path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" />
				{:else}
					<path stroke-linecap="round" stroke-linejoin="round" d="M4 6h16M4 12h16M4 18h16" />
				{/if}
			</svg>
		</button>
	</div>

	{#if menuOpen}
		<nav
			id="portal-mobile-menu"
			aria-label="Main"
			class="lg:hidden border-t border-gray-200 dark:border-gray-700 px-4 py-2"
		>
			{#each items as item (item.href)}
				<a
					href={item.href}
					aria-current={isActive(item.href) ? 'page' : undefined}
					class="pc-focus block rounded-md px-3 py-2 font-semibold uppercase text-sm {isActive(item.href)
						? 'portal-link bg-gray-100 dark:bg-gray-700/60'
						: 'text-slate-700 dark:text-gray-200 hover:bg-gray-100 dark:hover:bg-gray-700'}"
				>
					{item.label}
				</a>
			{/each}
			<div class="mt-2 flex items-center justify-between gap-3 border-t border-gray-200 dark:border-gray-700 px-3 pt-3 pb-1">
				<span class="truncate text-sm text-slate-600 dark:text-gray-300">{userName}</span>
				<span class="portal-theme-toggle ml-auto"><ThemeToggle /></span>
				<button
					type="button"
					class="pc-focus rounded-md border border-gray-300 dark:border-gray-500 px-4 py-1.5 text-sm font-semibold uppercase text-slate-700 dark:text-gray-100"
					onclick={onLogout}>Sign out</button
				>
			</div>
		</nav>
	{/if}
</header>
