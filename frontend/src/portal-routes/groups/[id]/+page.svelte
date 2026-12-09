<script>
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import PortalRecipientTable from '$lib/components/portal/PortalRecipientTable.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
	import { formatCount, isNotFound, isTurnedOff } from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	const id = $page.params.id;

	let group = $state(null);
	let notFound = $state(false);
	let turnedOff = $state(false);

	const loadRecipients = (query) => portalApi.groups.recipients(id, query);

	onMount(async () => {
		if (!$portalSession.policy.viewRecipients) return;
		const res = await portalApi.groups.get(id);
		if (!res.success) {
			if (isNotFound(res)) notFound = true;
			else if (isTurnedOff(res)) turnedOff = true;
			else if (res.statusCode !== 401) addToast('Failed to load the group', 'Error');
			return;
		}
		group = res.data;
	});
</script>

<PortalHeadTitle title={group?.name || 'Group'} />
<main>
	{#if notFound}
		<PortalNotFound back="/groups/" backLabel="Back to groups" />
	{:else if !$portalSession.policy.viewRecipients || turnedOff}
		<PortalTurnedOff />
	{:else if group}
		<nav class="mb-2 text-sm" aria-label="Breadcrumb">
			<a href="/groups/" class="pc-focus portal-link rounded-sm">Groups</a>
		</nav>
		<Headline preserveCase>{group.name}</Headline>
		<p class="mt-1 text-sm text-slate-600 dark:text-gray-300">
			{formatCount(group.recipientCount)}
			{group.recipientCount === 1 ? 'recipient' : 'recipients'}
		</p>
		<div class="mt-4">
			<PortalRecipientTable load={loadRecipients} />
		</div>
	{/if}
</main>
