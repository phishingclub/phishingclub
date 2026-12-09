<script>
	// The values to allow list the mail of a campaign or program in Microsoft
	// Defender Advanced Delivery: the lists of the admin allow listing, no
	// breakdown per template. Opened with open(id, name).
	import Modal from './PortalModal.svelte';
	import Button from '$lib/components/Button.svelte';
	import Note from '$lib/components/Note.svelte';
	import AllowListingSections from '$lib/components/AllowListingSections.svelte';
	import AllowListingSteps from '$lib/components/AllowListingSteps.svelte';
	import { portalApi } from '$lib/api/portalApi.js';
	import { ACCENT_BUTTON, TURNED_OFF_TEXT } from '$lib/portal/format.js';
	import { allowListingSections, allowListingCopyText } from '$lib/utils/allowListing.js';
	import { addToast } from '$lib/store/toast';

	/** @type {{ kind?: 'campaign'|'program' }} */
	let { kind = 'campaign' } = $props();

	let visible = $state(false);
	let isLoading = $state(false);
	let note = $state('');
	let name = $state('');
	let data = $state.raw(null);
	let showExact = $state(false);
	// ignores a slow answer for an earlier open
	let seq = 0;

	/** @param {string} id @param {string} title */
	export const open = async (id, title = '') => {
		const mine = ++seq;
		name = title;
		data = null;
		note = '';
		showExact = false;
		visible = true;
		isLoading = true;
		try {
			const load = kind === 'program' ? portalApi.programs.allowListing : portalApi.campaigns.allowListing;
			const res = await load(id);
			if (mine !== seq) return;
			if (!res.success) {
				if (res.statusCode === 403) note = TURNED_OFF_TEXT;
				else if (res.statusCode === 404) note = 'Not found';
				else if (res.statusCode !== 401) note = 'Failed to load the allow listing';
				return;
			}
			data = res.data;
		} finally {
			if (mine === seq) isLoading = false;
		}
	};

	const close = () => {
		visible = false;
		seq++;
		data = null;
	};

	const sections = $derived(allowListingSections(data, showExact));

	const copyAll = async () => {
		if (!data) return;
		try {
			await navigator.clipboard.writeText(allowListingCopyText(name, sections));
			addToast(
				`Copied allow listing with ${showExact ? 'exact' : 'whole domain'} simulation URL entries`,
				'Info'
			);
		} catch (e) {
			addToast('Failed to copy', 'Error');
		}
	};
</script>

<Modal headerText="Allow listing" {visible} onClose={close} width="lg">
	<div class="py-6 space-y-6 text-gray-700 dark:text-gray-300 transition-colors duration-200" data-allow-listing>
		{#if isLoading}
			<p class="text-sm">Loading allow listing information...</p>
		{:else if note}
			<Note boxed>{note}</Note>
		{:else if data}
			<p class="text-sm">
				Add these values to the <b>Advanced Delivery</b> policy in Microsoft Defender for Office 365
				as a third party phishing simulation, so the emails are delivered.
			</p>
			<AllowListingSections {sections} bind:showExact>
				{#snippet exact()}
					<label class="mt-2 inline-flex items-center gap-2 text-sm cursor-pointer">
						<input
							type="checkbox"
							class="h-4 w-4 rounded cursor-pointer focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--portal-accent)]"
							style="accent-color: var(--portal-accent);"
							bind:checked={showExact}
							data-allow-listing-exact
						/>
						Show exact entries
					</label>
				{/snippet}
			</AllowListingSections>
			<AllowListingSteps linkClass="pc-focus portal-link rounded-sm font-medium hover:underline" />
		{/if}
	</div>
	<div
		class="sticky bottom-0 -mx-4 sm:-mx-8 px-4 sm:px-8 py-4 border-t-2 border-gray-200 dark:border-gray-700 bg-white dark:bg-gray-800 flex flex-wrap justify-end gap-2 transition-colors duration-200"
	>
		<Button variant="secondary" size="small" onclick={close}>Close</Button>
		<Button backgroundColor={ACCENT_BUTTON} size="medium" disabled={!data} onclick={copyAll}>Copy All</Button>
	</div>
</Modal>
