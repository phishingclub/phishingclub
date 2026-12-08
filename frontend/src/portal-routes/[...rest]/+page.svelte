<script>
	// any path no page matches; shown here so the router does not throw a not found error.
	// It matches every path, so a link to a server route (the SSO login) needs
	// data-sveltekit-reload or the router keeps it in the app.
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
</script>

<PortalHeadTitle title="Not found" />
<PortalNotFound />
