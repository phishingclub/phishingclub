<script>
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import PortalRecipientTable from '$lib/components/portal/PortalRecipientTable.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
</script>

<PortalHeadTitle title="Recipients" />
<main>
	{#if $portalSession.policy.viewRecipients}
		<Headline>Recipients</Headline>
		<div class="mt-4">
			<PortalRecipientTable load={portalApi.recipients.list} />
		</div>
	{:else}
		<PortalTurnedOff />
	{/if}
</main>
