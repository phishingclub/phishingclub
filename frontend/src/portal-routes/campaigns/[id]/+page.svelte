<script>
	import { onMount, onDestroy } from 'svelte';
	import { page } from '$app/stores';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import StatTiles from '$lib/components/StatTiles.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import Note from '$lib/components/Note.svelte';
	import ToolTip from '$lib/components/ToolTip.svelte';
	import Button from '$lib/components/Button.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import EventName from '$lib/components/table/EventName.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import PortalOutcome from '$lib/components/portal/PortalOutcome.svelte';
	import PortalGroupResults from '$lib/components/portal/PortalGroupResults.svelte';
	import PortalModal from '$lib/components/portal/PortalModal.svelte';
	import PortalAllowListingModal from '$lib/components/portal/PortalAllowListingModal.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession, showsGroups, showsNamed } from '$lib/portal/session.js';
	import {
		stateBadge,
		formatDateTime,
		formatShortDateTime,
		pageQuery,
		isNotFound,
		isTurnedOff,
		TURNED_OFF_TEXT,
		ACCENT_BUTTON,
		shareOf
	} from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';
	import { reportResult } from '$lib/portal/report.js';

	// the timeline uses the names of the outcome columns, and short names
	// for the before and after page and the training steps
	const EVENT_LABELS = {
		campaign_recipient_message_sent: 'Sent',
		campaign_recipient_message_read: 'Read',
		campaign_recipient_before_page_visited: 'Before page',
		campaign_recipient_page_visited: 'Clicked',
		campaign_recipient_after_page_visited: 'After page',
		campaign_recipient_submitted_data: 'Submitted',
		campaign_recipient_reported: 'Reported',
		campaign_recipient_training_started: 'Training started',
		campaign_recipient_training_completed: 'Training completed'
	};

	const id = $page.params.id;

	let campaign = $state.raw(null);
	let notFound = $state(false);
	let turnedOff = $state(false);
	let isDownloading = $state(false);
	let allowListingModal;

	const policy = $derived($portalSession.policy);
	const isAnon = $derived(!!campaign?.isAnonymous);
	const isAnonymized = $derived(!!campaign?.isAnonymized);
	const hasResults = $derived(!!campaign && campaign.state !== 'upcoming' && !!campaign.stats);
	const showGroups = $derived(hasResults && showsGroups(policy));
	const showRecipients = $derived(
		!!recipientParams && hasResults && showsNamed(policy) && !isAnon && !isAnonymized
	);
	const showTimeline = $derived(
		!!eventParams && hasResults && policy.showEventTimes && !isAnon && !isAnonymized
	);
	const showClient = $derived(policy.showEventClient);
	// outcome cells hold Yes or a dash, the time is on hover. The table box is
	// 1164 px wide at 1280 and at most 1420 px, so Name, Email and the five
	// outcome columns fit, Department from 2xl
	const canDownload = $derived(policy.downloadReports && campaign?.state === 'completed');

	// the result tiles, each share against an earlier step as on the admin page
	const share = shareOf;
	const tiles = $derived.by(() => {
		const r = campaign?.stats;
		if (!r) return [];
		const of = (v, steps) => steps.map(([label, base]) => share(v, base, label));
		const ofRecipients = ['of recipients', r.recipients];
		const ofSent = ['of sent', r.sent];
		const ofReads = ['of reads', r.read];
		const ofVisits = ['of clicked', r.clicked];
		const list = [
			{ key: 'recipients', title: 'Recipients', value: r.recipients, color: 'text-recipients', icon: 'recipients' },
			{ key: 'sent', title: 'Sent', value: r.sent, color: 'text-message-sent', icon: 'sent', percentages: of(r.sent, [ofRecipients]) },
			{ key: 'read', title: 'Read', value: r.read, color: 'text-message-read', icon: 'read', percentages: of(r.read, [ofRecipients, ofSent]) }
		];
		if (campaign.isTraining) {
			list.push(
				{ key: 'trainingStarted', title: 'Training started', value: r.trainingStarted, color: 'text-training-started', icon: 'training', percentages: of(r.trainingStarted, [ofRecipients, ofSent, ofReads]) },
				{ key: 'trainingCompleted', title: 'Training completed', value: r.trainingCompleted, color: 'text-training-completed', icon: 'completed', percentages: of(r.trainingCompleted, [ofRecipients, ofSent, ofReads]) }
			);
		} else {
			list.push(
				{ key: 'clicked', title: 'Clicked', value: r.clicked, color: 'text-page-visited', icon: 'clicked', percentages: of(r.clicked, [ofRecipients, ofSent, ofReads]) },
				{ key: 'submitted', title: 'Submitted', value: r.submitted, color: 'text-submitted-data', icon: 'submitted', percentages: of(r.submitted, [ofRecipients, ofSent, ofReads, ofVisits]) },
				{ key: 'reported', title: 'Reported', value: r.reported, color: 'text-reported dark:text-slate-300', icon: 'reported', percentages: of(r.reported, [ofRecipients, ofSent, ofReads, ofVisits]) }
			);
		}
		return list;
	});

	// recipient outcomes
	// created once the campaign shows the table, so a hidden table adds nothing to the URL
	let recipientParams = $state.raw(null);
	const recipientSort = { name: 'name', email: 'email', department: 'department' };
	let recipients = $state.raw([]);
	let recipientsNext = $state(false);
	let recipientsLoading = $state(false);
	let recipientsOff = $state(false);
	const loadRecipients = async () => {
		recipientsLoading = true;
		try {
			const res = await portalApi.campaigns.recipients(id, pageQuery(recipientParams, recipientSort));
			if (res.success) {
				recipients = res.data?.rows ?? [];
				recipientsNext = !!res.data?.hasNextPage;
			} else if (isTurnedOff(res)) {
				recipientsOff = true;
			} else if (res.statusCode !== 401) {
				addToast('Failed to load the recipients', 'Error');
			}
		} finally {
			recipientsLoading = false;
		}
	};

	// timeline events
	let eventParams = $state.raw(null);
	const eventSort = { time: 'created_at' };
	let events = $state.raw([]);
	let eventsNext = $state(false);
	let eventsLoading = $state(false);
	let eventsOff = $state(false);
	const loadEvents = async () => {
		eventsLoading = true;
		try {
			const res = await portalApi.campaigns.timeline(id, pageQuery(eventParams, eventSort));
			if (res.success) {
				events = res.data?.rows ?? [];
				eventsNext = !!res.data?.hasNextPage;
			} else if (isTurnedOff(res)) {
				eventsOff = true;
			} else if (res.statusCode !== 401) {
				addToast('Failed to load the timeline', 'Error');
			}
		} finally {
			eventsLoading = false;
		}
	};

	const loadGroups = async (by) => {
		const res = await portalApi.campaigns.groups(id, by);
		if (isTurnedOff(res)) return { turnedOff: true };
		return res.success ? res.data : null;
	};

	// the emails and phishing domains, when the policy shows them for this
	// campaign
	let details = $state.raw(null);
	const allowsDetails = (c) =>
		policy.campaignDetails === 'always' || (policy.campaignDetails === 'afterClose' && !!c.closedAt);
	const detailEmails = $derived(details?.emails ?? []);
	const loadDetails = async () => {
		const res = await portalApi.campaigns.details(id);
		if (res.success) {
			details = res.data;
		} else if (!isTurnedOff(res) && !isNotFound(res) && res.statusCode !== 401) {
			addToast('Failed to load the details', 'Error');
		}
	};
	// the first emails show, the rest on request so a large pool keeps the card short
	const EMAILS_SHOWN = 4;
	let allEmails = $state(false);
	const shownEmails = $derived(allEmails ? detailEmails : detailEmails.slice(0, EMAILS_SHOWN));
	const emailGrid = $derived(shownEmails.length > 1);
	const rowCls = 'flex justify-between gap-4';
	const labelCls = 'shrink-0 text-gray-600 dark:text-gray-400';
	const valueCls = 'min-w-0 text-right break-words';
	const dividerCls = 'pt-2.5 border-t border-gray-100 dark:border-gray-700';
	// a training campaign sends no phishing, so its domains are just domains
	const domainLabel = (n, training) =>
		`${training ? 'Domain' : 'Phishing domain'}${n > 1 ? 's' : ''}:`;
	const sender = (e) => (e.fromName ? `${e.fromName} <${e.fromAddress}>` : e.fromAddress);

	// the previews of an email, only those the server gave a key for. The
	// server renders them with sample data and serves them sandboxed, so the
	// frame runs the template's own scripts without the portal session.
	const PREVIEW_LABELS = { email: 'Email', before: 'Before page', landing: 'Landing page', after: 'After page' };
	const previewsOf = (e) =>
		Object.keys(PREVIEW_LABELS)
			.filter((kind) => e.preview?.[kind])
			.map((kind) => ({ kind, key: e.preview[kind], label: PREVIEW_LABELS[kind] }));
	let previewTitle = $state('');
	let previewURL = $state('');
	let isPreviewVisible = $state(false);
	let isPreviewExpanded = $state(false);
	const openPreview = (p) => {
		previewTitle = p.label;
		previewURL = portalApi.campaigns.previewURL(id, p.key);
		isPreviewVisible = true;
	};

	const download = async () => {
		isDownloading = true;
		try {
			const res = await portalApi.campaigns.downloadReport(id);
			reportResult(res);
		} finally {
			isDownloading = false;
		}
	};

	onMount(async () => {
		const res = await portalApi.campaigns.get(id);
		if (!res.success) {
			if (isNotFound(res)) notFound = true;
			else if (isTurnedOff(res)) turnedOff = true;
			else if (res.statusCode !== 401) addToast('Failed to load the campaign', 'Error');
			return;
		}
		const c = res.data;
		const results = c.state !== 'upcoming' && !!c.stats;
		const personal = results && !c.isAnonymous && !c.isAnonymized;
		if (personal && showsNamed(policy)) {
			recipientParams = newTableURLParams({ prefix: 'r', sortBy: 'name', sortOrder: 'asc', noScroll: true });
			recipientParams.onChange(loadRecipients);
		}
		if (personal && policy.showEventTimes) {
			eventParams = newTableURLParams({ prefix: 't', sortBy: 'time', sortOrder: 'desc', noScroll: true });
			eventParams.onChange(loadEvents);
		}
		campaign = c;
		if (recipientParams) loadRecipients();
		if (eventParams) loadEvents();
		if (allowsDetails(c)) loadDetails();
	});
	onDestroy(() => {
		recipientParams?.unsubscribe();
		eventParams?.unsubscribe();
	});
</script>

<PortalHeadTitle title={campaign?.name || 'Campaign'} />
<main>
	{#if notFound}
		<PortalNotFound back="/campaigns/" backLabel="Back to campaigns" />
	{:else if turnedOff}
		<PortalTurnedOff back="/campaigns/" backLabel="Back to campaigns" />
	{:else if campaign}
		<nav class="mb-2 text-sm" aria-label="Breadcrumb">
			<a href="/campaigns/" class="pc-focus portal-link rounded-sm">Campaigns</a>
		</nav>
		<div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3">
			<div class="min-w-0 flex flex-wrap items-center gap-x-3 gap-y-1">
				<Headline preserveCase>{campaign.name}</Headline>
				<StatusBadge tone={stateBadge(campaign.state).tone}>{stateBadge(campaign.state).label}</StatusBadge>
				{#if campaign.isAnonymous}
					<span class="inline-flex items-center"
						><Tag>Anonymous</Tag><ToolTip>Totals and group sizes only, never per person.</ToolTip></span
					>
				{:else if campaign.isAnonymized}
					<span class="inline-flex items-center"
						><Tag>Anonymized</Tag><ToolTip>Totals and group sizes only.</ToolTip></span
					>
				{/if}
				{#if campaign.isTraining}<Tag>Training</Tag>{/if}
				{#if campaign.isTest}<Tag>Test</Tag>{/if}
			</div>
			{#if policy.allowListing || canDownload}
				<div class="flex flex-wrap gap-2">
					{#if policy.allowListing}
						<Button variant="secondary" size="large" onclick={() => allowListingModal.open(id, campaign.name)}
							>Allow listing</Button
						>
					{/if}
					{#if canDownload}
						<Button backgroundColor={ACCENT_BUTTON} size="large" disabled={isDownloading} onclick={download}
							>Download report</Button
						>
					{/if}
				</div>
			{/if}
		</div>
		<dl class="mt-2 flex flex-wrap gap-x-8 gap-y-1 text-sm text-slate-700 dark:text-gray-200">
			{#if campaign.sendStartAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">Start</dt> <dd class="inline">{formatDateTime(campaign.sendStartAt)}</dd></div>
			{/if}
			{#if campaign.sendEndAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">End</dt> <dd class="inline">{formatDateTime(campaign.sendEndAt)}</dd></div>
			{/if}
			{#if campaign.closedAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">Closed</dt> <dd class="inline">{formatDateTime(campaign.closedAt)}</dd></div>
			{/if}
		</dl>

		{#if campaign.state === 'upcoming'}
			<Note boxed class="mt-4">Not started yet</Note>
		{:else if tiles.length}
			<StatTiles {tiles} class="mt-6" />
		{/if}

		{#if details}
			<!-- right after the summary, above the group results and tables. The group
			     results add their own top space -->
			<section
				class="mt-6 {showGroups ? '' : 'mb-8'} w-full max-w-xl {emailGrid ? 'lg:max-w-none' : ''} bg-white dark:bg-gray-900/80 p-4 sm:p-6 rounded-lg ring-1 ring-slate-200 dark:ring-gray-600/40 transition-colors duration-200"
				data-section="details"
			>
				<h2
					class="text-lg font-semibold text-pc-darkblue dark:text-white mb-4 pb-2 border-b border-gray-200 dark:border-gray-700"
				>
					Details
				</h2>
				<div class="space-y-2.5 text-sm text-slate-700 dark:text-gray-200">
					{#if details.domains.length}
						<div class={rowCls} data-section="detail-domains">
							<span class={labelCls}>{domainLabel(details.domains.length, campaign.isTraining)}</span>
							<span class="{valueCls} break-all">
								{#each details.domains as d}<span class="block">{d}</span>{/each}
							</span>
						</div>
					{/if}
					{#if !detailEmails.length}
						<p class="text-gray-600 dark:text-gray-400">No emails to show</p>
					{/if}
					<!-- several emails sit side by side on wide screens -->
					<div class={emailGrid ? 'grid gap-x-8 gap-y-2.5 lg:grid-cols-2 2xl:grid-cols-3' : 'space-y-2.5'}>
					{#each shownEmails as e, i}
						<!-- one group of rows per email, a light line between them -->
						<div
							class="space-y-2.5 {emailGrid || i > 0 || details.domains.length ? dividerCls : ''}"
							data-detail-email
						>
							{#if e.language}
								<div class={rowCls}>
									<span class={labelCls}>Language:</span>
									<span class={valueCls}>{e.language}</span>
								</div>
							{/if}
							<div class={rowCls}>
								<span class={labelCls}>Subject:</span>
								<span class={valueCls}>{e.subject}</span>
							</div>
							<div class={rowCls} title={sender(e)}>
								<span class={labelCls}>From:</span>
								<span class={valueCls}>
									{#if e.fromName}<span class="block">{e.fromName}</span>{/if}
									<span class="block break-all text-slate-500 dark:text-gray-400">{e.fromAddress}</span>
								</span>
							</div>
							{#if previewsOf(e).length}
								<div class={rowCls} data-detail-previews>
									<span class={labelCls}>Preview:</span>
									<span class="{valueCls} flex flex-wrap justify-end gap-x-3 gap-y-1">
										{#each previewsOf(e) as p}
											<button
												type="button"
												class="pc-focus portal-link rounded-sm hover:underline"
												data-preview={p.kind}
												onclick={() => openPreview(p)}>{p.label}</button
											>
										{/each}
									</span>
								</div>
							{/if}
						</div>
					{/each}
					</div>
					{#if detailEmails.length > EMAILS_SHOWN && !allEmails}
						<div class="{dividerCls} text-right">
							<button type="button" class="pc-focus portal-link rounded-sm hover:underline" onclick={() => (allEmails = true)}
								>Show all {detailEmails.length} emails</button
							>
						</div>
					{/if}
				</div>
			</section>
		{/if}

		<PortalModal
			headerText={previewTitle}
			width="xl"
			fullscreen={isPreviewExpanded}
			bind:visible={isPreviewVisible}
			onClose={() => {
				previewURL = '';
				isPreviewExpanded = false;
			}}
		>
			<div class="py-4 sm:py-6 {isPreviewExpanded ? 'flex-1 flex flex-col min-h-0' : ''}">
				<div class="mb-3 flex items-center justify-between gap-3">
					<Note>Shown with sample recipient data.</Note>
					<button
						type="button"
						onclick={() => (isPreviewExpanded = !isPreviewExpanded)}
						aria-expanded={isPreviewExpanded}
						aria-label={isPreviewExpanded ? 'Collapse preview' : 'Expand preview'}
						title={isPreviewExpanded ? 'Collapse preview' : 'Expand preview'}
						class="h-8 inline-flex flex-shrink-0 items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--portal-accent)] bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600"
						data-preview-expand
					>
						{#if !isPreviewExpanded}
							<svg class="h-4 w-4" viewBox="0 0 20 20" fill="none" aria-hidden="true">
								<path d="M4 8V4h4M16 8V4h-4M4 12v4h4M16 12v4h-4" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
								<path d="M4 4l5 5M16 4l-5 5M4 16l5-5M16 16l-5-5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
							</svg>
							<span class="hidden sm:inline">Expand</span>
						{:else}
							<svg class="h-4 w-4" viewBox="0 0 20 20" fill="none" aria-hidden="true">
								<path d="M9 4h-5v5M11 4h5v5M9 16h-5v-5M11 16h5v-5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
								<path d="M9 9l-5-5M11 9l5-5M9 11l-5 5M11 11l5 5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
							</svg>
							<span class="hidden sm:inline">Collapse</span>
						{/if}
					</button>
				</div>
				{#if previewURL}
					<!-- the server sends the same sandbox policy, this attribute keeps
					     the frame sandboxed too -->
					<iframe
						title={previewTitle}
						src={previewURL}
						sandbox="allow-scripts allow-forms allow-popups allow-modals"
						referrerpolicy="no-referrer"
						class="block w-full {isPreviewExpanded ? 'flex-1 min-h-0' : 'h-[70vh]'} rounded border border-gray-200 dark:border-gray-700 bg-white"
						data-preview-frame
					></iframe>
				{/if}
			</div>
		</PortalModal>

		{#if showGroups}
			<section class="mt-8" data-section="groups">
				<PortalGroupResults load={loadGroups} isTraining={campaign.isTraining} />
			</section>
		{/if}

		{#if showRecipients}
			<section class="mt-2" data-section="recipients">
				<SubHeadline>Recipients</SubHeadline>
				{#if recipientsOff}
					<Note boxed class="mt-4 mb-8">{TURNED_OFF_TEXT}</Note>
				{:else}
				<div class="mt-4">
					<Table
						columns={[
							{ column: 'Name', size: 'large' },
							{ column: 'Email', size: 'large', hideBelow: 'md' },
							{ column: 'Department', size: 'medium', hideBelow: '2xl' },
							{ column: 'Sent', size: 'small', compact: true },
							{ column: 'Read', size: 'small', compact: true },
							...(campaign.isTraining
								? [
										{ column: 'Training started', size: 'small', compact: true },
										{ column: 'Training completed', size: 'small', compact: true }
									]
								: [
										{ column: 'Clicked', size: 'small', compact: true },
										{ column: 'Submitted', size: 'small', compact: true }
									]),
							{ column: 'Reported', size: 'small', compact: true }
						]}
						sortable={['Name', 'Email', 'Department']}
						hasData={recipients.length > 0}
						plural="recipients"
						pagination={recipientParams}
						hasActions={false}
						isGhost={recipientsLoading}
						hasNextPage={recipientsNext}
					>
						{#each recipients as r, i (r.recipientId ?? `row-${i}`)}
							<TableRow>
								{#if r.recipientId && policy.viewRecipients}
									<TableCellLink href={`/recipients/${r.recipientId}/`} title={r.name} wrap>{r.name}</TableCellLink>
								{:else}
									<TableCell value={r.name} wrap />
								{/if}
								<TableCell value={r.email} hideBelow="md" />
								<TableCell value={r.department} hideBelow="2xl" />
								<PortalOutcome done={r.sent} at={r.sentAt} />
								<PortalOutcome done={r.read} at={r.readAt} />
								{#if campaign.isTraining}
									<PortalOutcome done={r.trainingStarted} at={r.trainingStartedAt} />
									<PortalOutcome done={r.trainingCompleted} at={r.trainingCompletedAt} />
								{:else}
									<PortalOutcome done={r.clicked} at={r.clickedAt} />
									<PortalOutcome done={r.submitted} at={r.submittedAt} />
								{/if}
								<PortalOutcome done={r.reported} at={r.reportedAt} />
							</TableRow>
						{/each}
					</Table>
				</div>
				{/if}
			</section>
		{/if}

		{#if showTimeline}
			<section class="mt-2" data-section="timeline">
				<SubHeadline>Timeline</SubHeadline>
				{#if eventsOff}
					<Note boxed class="mt-4 mb-8">{TURNED_OFF_TEXT}</Note>
				{:else}
				<div class="mt-4">
					<Table
						columns={[
							{ column: 'Time', size: 'medium', compact: true },
							{ column: 'Event', size: 'large', compact: true },
							{ column: 'Recipient', size: 'large', compact: true },
							...(showClient
								? [
										{ column: 'IP address', size: 'medium', hideBelow: 'lg' },
										{ column: 'User agent', size: 'large', hideBelow: 'lg' }
									]
								: [])
						]}
						sortable={['Time']}
						hasData={events.length > 0}
						plural="events"
						pagination={eventParams}
						noSearch
						hasActions={false}
						isGhost={eventsLoading}
						hasNextPage={eventsNext}
					>
						{#each events as e (e.id)}
							<TableRow>
								<TableCell value={formatShortDateTime(e.createdAt)} wrap />
								<!-- the label wraps instead of being cut, less padding on phones -->
								<td class="pl-2 pr-1 sm:pl-4 sm:pr-4 overflow-hidden max-w-0"><EventName eventName={e.eventName} label={EVENT_LABELS[e.eventName] ?? ''} wrap /></td>
								<TableCell value={e.recipientName} wrap />
								{#if showClient}
									<TableCell value={e.ipAddress} hideBelow="lg" />
									<TableCell value={e.userAgent} hideBelow="lg" />
								{/if}
							</TableRow>
						{/each}
					</Table>
				</div>
				{/if}
			</section>
		{/if}
	{/if}
</main>
<PortalAllowListingModal kind="campaign" bind:this={allowListingModal} />
