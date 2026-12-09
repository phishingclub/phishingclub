<script>
	// The plan of one recipient in a program: planned send dates and windows
	// only, never which template is sent. Opened with open(programID,
	// recipientID, title).
	import Modal from './PortalModal.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { formatShortDateTime, TURNED_OFF_TEXT } from '$lib/portal/format.js';
	import Note from '$lib/components/Note.svelte';
	import { dayDate } from '$lib/utils/programSchedule.js';
	import { formatWeekDay, plural } from '$lib/utils/programText.js';
	import { addToast } from '$lib/store/toast';

	let title = $state('');
	let visible = $state(false);
	let plan = $state(null);
	let isLoading = $state(false);
	// a plain note in place of the table when the plan can not be shown
	let note = $state('');
	let seq = 0;

	const endedText = {
		completed: 'Completed all sends of the program',
		exited: 'Removed from the program groups',
		stopped: 'Still active when the program closed'
	};
	const statusText = { sent: 'Sent', scheduled: 'Scheduled', notSent: 'Not sent yet' };

	const windowText = (w) => {
		if (!w) return '';
		if (w.afterEnd) return 'After the program ends';
		return w.firstDay === w.lastDay
			? formatWeekDay(dayDate(w.firstDay))
			: `${formatWeekDay(dayDate(w.firstDay))} to ${formatWeekDay(dayDate(w.lastDay))}`;
	};

	/** @param {string} programID @param {string} recipientID @param {string} name */
	export const open = async (programID, recipientID, name) => {
		title = name;
		visible = true;
		plan = null;
		note = '';
		const mine = ++seq;
		isLoading = true;
		try {
			const res = await portalApi.programs.recipientSchedule(programID, recipientID);
			if (mine !== seq) return;
			if (!res.success) {
				if (res.statusCode === 403) note = TURNED_OFF_TEXT;
				else if (res.statusCode === 404) note = 'Not in the program';
				else if (res.statusCode !== 401) addToast('Failed to load the schedule', 'Error');
				return;
			}
			plan = res.data;
		} finally {
			if (mine === seq) isLoading = false;
		}
	};

	const close = () => {
		visible = false;
		seq++;
	};

	let rows = $derived(plan?.rows ?? []);
	let ended = $derived(plan ? endedText[plan.enrollmentStatus] : '');
	let nextWindows = $derived((plan?.nextWindows ?? []).filter((w) => !w.afterEnd).slice(0, 4));
</script>

<Modal headerText={`Schedule: ${title}`} {visible} onClose={close} width="lg">
	<div class="py-6 w-full">
		{#if plan}
			<p class="mb-3 text-sm text-gray-700 dark:text-gray-200">
				Round {plan.round}: {plan.sent} of {plural(plan.templateCount, 'send')} done this round.
				{#if ended}{ended}{/if}
			</p>
		{/if}
		{#if note}
			<Note boxed>{note}</Note>
		{:else}
		<Table
			columns={[
				{ column: 'Send', size: 'small' },
				{ column: 'Status', size: 'small' },
				{ column: 'When', size: 'large' }
			]}
			hasActions={false}
			plural="sends"
			hasData={rows.length > 0}
			hasNextPage={false}
			isGhost={isLoading}
		>
			{#each rows as r, i (i)}
				<TableRow>
					<TableCell>
						<span class="flex items-center gap-2">
							{i + 1}
							{#if r.training}<Tag>Training</Tag>{/if}
						</span>
					</TableCell>
					<TableCell>
						{#if r.status === 'notSent'}
							<span class="text-gray-400 dark:text-gray-500">{statusText.notSent}</span>
						{:else}
							<StatusBadge tone={r.status === 'sent' ? 'neutral' : 'info'}>{statusText[r.status] ?? ''}</StatusBadge>
						{/if}
					</TableCell>
					<TableCell>
						{#if r.status === 'sent' && r.sentAt}
							{formatShortDateTime(r.sentAt)}
						{:else if r.status === 'scheduled' && r.scheduledAt}
							{formatShortDateTime(r.scheduledAt)}
						{:else if r.window}
							{r.window.afterEnd ? '' : 'Window: '}{windowText(r.window)}
						{:else}
							<span class="text-gray-400 dark:text-gray-500">Picked at send time</span>
						{/if}
					</TableCell>
				</TableRow>
			{/each}
		</Table>
		{/if}
		{#if plan && !ended && nextWindows.length && rows.some((r) => r.status === 'notSent' && !r.window)}
			<p class="mt-3 text-sm text-gray-600 dark:text-gray-300">
				Next windows: {nextWindows.map(windowText).join(', ')}.
			</p>
		{/if}
	</div>
</Modal>
