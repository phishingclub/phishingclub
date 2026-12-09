<script>
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import StatTiles from '$lib/components/StatTiles.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import CampaignTrendChart from '$lib/components/CampaignTrendChart.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import PortalNameCell from '$lib/components/portal/PortalNameCell.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import Note from '$lib/components/Note.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
	import { stateBadge, formatCount } from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	let data = $state.raw(null);
	let isLoading = $state(true);

	const policy = $derived($portalSession.policy);

	const tiles = $derived(
		data
		? [
				{
					key: 'active',
					title: 'Active campaigns',
					value: data.campaigns?.active ?? 0,
					color: 'text-campaign-active',
					icon: 'active',
					href: '/campaigns/?tab=active'
				},
				...(data.campaigns?.upcoming != null
					? [
							{
								key: 'upcoming',
								title: 'Upcoming campaigns',
								value: data.campaigns.upcoming,
								color: 'text-campaign-scheduled',
								icon: 'scheduled',
								href: '/campaigns/?tab=upcoming'
							}
						]
					: []),
				{
					key: 'completed',
					title: 'Completed campaigns',
					value: data.campaigns?.completed ?? 0,
					color: 'text-campaign-completed',
					icon: 'completed',
					href: '/campaigns/?tab=completed'
				},
				...(data.programs
					? [
							{
								key: 'programs',
								title: 'Active programs',
								value: data.programs.active ?? 0,
								color: 'text-campaign-active',
								icon: 'programs',
								href: '/programs/?tab=active'
							}
						]
					: []),
				...(data.recipients != null
					? [
							{
								key: 'recipients',
								title: 'Recipients',
								value: data.recipients,
								color: 'text-recipients',
								icon: 'recipients',
								href: '/recipients/'
							}
						]
					: [])
			]
		: []
	);

	// nothing made yet for the company: one short note in place of the empty sections
	const isEmpty = $derived(
		!!data &&
			!data.recentCampaigns?.length &&
			!data.recentPrograms?.length &&
			!data.campaigns?.active &&
			!data.campaigns?.completed &&
			!data.campaigns?.upcoming
	);
	// the trend shows once a campaign is completed; the chart names how many it shows
	const hasTrend = $derived((data?.trend ?? []).some((s) => s.campaignClosedAt));

	const listColumns = [
		{ column: 'Name', size: 'medium', compact: true },
		{ column: 'Status', size: 'small', compact: true },
		{ column: 'Recipients', size: 'small', alignText: 'right', hideBelow: 'sm' }
	];

	onMount(async () => {
		try {
			const res = await portalApi.dashboard.get();
			if (!res.success) {
				if (res.statusCode !== 401) addToast('Failed to load the dashboard', 'Error');
				return;
			}
			data = res.data;
		} catch (e) {
			console.error('failed to load the dashboard', e);
			addToast('Failed to load the dashboard', 'Error');
		} finally {
			isLoading = false;
		}
	});
</script>

<PortalHeadTitle title="Dashboard" />
<main>
	<Headline>Dashboard</Headline>

	{#if data}
		<StatTiles {tiles} class="mt-4" />
	{/if}

	{#if isEmpty}
		<Note boxed class="mt-6">Nothing to show yet</Note>
	{:else}
		{#if hasTrend}
			<section class="mt-8" data-section="results">
				<SubHeadline>Trend</SubHeadline>
				<div class="mt-4 w-full">
					<CampaignTrendChart
						campaignStats={data?.trend ?? []}
						{isLoading}
						onCampaignClick={(id) => goto(`/campaigns/${id}/`)}
						axisColorDark="#6B7280"
					/>
				</div>
			</section>
		{/if}

		<section class="mt-8" data-section="recent-campaigns">
			<div class="flex items-center justify-between gap-4">
				<SubHeadline>Recent campaigns</SubHeadline>
				<a href="/campaigns/" class="pc-focus portal-link rounded-sm text-sm font-semibold">View all</a>
			</div>
			<div class="mt-4">
				<Table
					columns={listColumns}
					hasData={!!data?.recentCampaigns?.length}
					plural="campaigns"
					hasActions={false}
					isGhost={isLoading}
				>
					{#each data?.recentCampaigns ?? [] as c (c.id)}
						<TableRow>
							<PortalNameCell href={`/campaigns/${c.id}/`} name={c.name}>
								{#if c.isAnonymous}<Tag title="Results are shown without names">Anonymous</Tag>{/if}
								{#if c.isTraining}<Tag>Training</Tag>{/if}
								{#if c.isTest}<Tag>Test</Tag>{/if}
							</PortalNameCell>
							<td class="pl-4 pr-4 whitespace-nowrap">
								<StatusBadge tone={stateBadge(c.state).tone}>{stateBadge(c.state).label}</StatusBadge>
							</td>
							<TableCell value={formatCount(c.recipientCount)} alignText="right" hideBelow="sm" />
						</TableRow>
					{/each}
				</Table>
			</div>
		</section>

		{#if policy.viewPrograms && data?.recentPrograms?.length}
			<section class="mt-2" data-section="recent-programs">
				<div class="flex items-center justify-between gap-4">
					<SubHeadline>Recent programs</SubHeadline>
					<a href="/programs/" class="pc-focus portal-link rounded-sm text-sm font-semibold">View all</a>
				</div>
				<div class="mt-4">
					<Table columns={listColumns} hasData plural="programs" hasActions={false}>
						{#each data.recentPrograms as p (p.id)}
							<TableRow>
								<PortalNameCell href={`/programs/${p.id}/`} name={p.name}>
									{#if p.isAnonymous}<Tag title="Results are shown without names">Anonymous</Tag>{/if}
								</PortalNameCell>
								<td class="pl-4 pr-4 whitespace-nowrap">
									<StatusBadge tone={stateBadge(p.state).tone}>{stateBadge(p.state).label}</StatusBadge>
								</td>
								<TableCell value={formatCount(p.recipientCount)} alignText="right" hideBelow="sm" />
							</TableRow>
						{/each}
					</Table>
				</div>
			</section>
		{/if}
	{/if}
</main>
