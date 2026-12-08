<script>
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalStateList from '$lib/components/portal/PortalStateList.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
</script>

<PortalHeadTitle title="Programs" />
<main>
	{#if $portalSession.policy.viewPrograms}
		<Headline>Programs</Headline>
		<div class="mt-4">
			<PortalStateList kind="programs" load={portalApi.programs.list} />
		</div>
	{:else}
		<PortalTurnedOff />
	{/if}
</main>
