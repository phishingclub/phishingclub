<script>
	import { portalBranding } from '$lib/portal/branding.js';

	let { title = '' } = $props();
</script>

<svelte:head>
	<title>{title ? `${title} - ` : ''}{$portalBranding.title}</title>
</svelte:head>
