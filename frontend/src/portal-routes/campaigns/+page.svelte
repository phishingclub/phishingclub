<script>
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalStateList from '$lib/components/portal/PortalStateList.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
</script>

<PortalHeadTitle title="Campaigns" />
<main>
	<Headline>Campaigns</Headline>
	<div class="mt-4">
		<PortalStateList kind="campaigns" load={portalApi.campaigns.list} />
	</div>
</main>
