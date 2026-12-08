<script>
	import { portalBranding } from '$lib/portal/branding.js';

	export let title = '';
</script>

<svelte:head>
	<title>{title ? `${title} - ` : ''}{$portalBranding.title}</title>
</svelte:head>
