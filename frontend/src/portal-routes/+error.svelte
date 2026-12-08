<script>
	import { page } from '$app/stores';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
</script>

<PortalHeadTitle title="Not found" />
{#if $page.status === 404}
	<PortalNotFound />
{:else}
	<div class="py-16 text-center">
		<h1 class="text-2xl sm:text-3xl font-bold uppercase text-gray-600 dark:text-gray-300">
			Something went wrong
		</h1>
		<p class="mt-4 text-slate-700 dark:text-gray-200">Reload the page</p>
	</div>
{/if}
