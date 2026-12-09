<script>
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { immediateResponseHandler } from '$lib/api/middleware.js';
	import { addToast } from '$lib/store/toast';
	import { hideIsLoading, showIsLoading } from '$lib/store/loading';
	import { displayMode, DISPLAY_MODE } from '$lib/store/displayMode';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import RadioOption from '$lib/components/RadioOption.svelte';
	import Form from '$lib/components/Form.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';
	import CampaignDefaultsModal from '$lib/components/modal/CampaignDefaultsModal.svelte';
	import CampaignDefaultsStatus from '$lib/components/company/CampaignDefaultsStatus.svelte';

	let loaded = $state(false);
	let currentDisplayMode = $state(DISPLAY_MODE.WHITEBOX);
	let displayModeError = $state('');

	let formValues = $state({
		maxFileSize: null,
		repeatOffenderMonths: null,
		timeZone: ''
	});

	// the zones the server accepts, the same areas as a campaign time zone.
	// empty is the server's own zone
	const TIME_ZONE_AREAS = [
		'Africa', 'America', 'Antarctica', 'Arctic', 'Asia', 'Atlantic',
		'Australia', 'Europe', 'Indian', 'Pacific', 'Etc'
	];
	const supportedZones =
		typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [];
	const timeZoneOptions = [
		{ value: '', label: 'Server time zone' },
		{ value: 'UTC', label: 'UTC' },
		...supportedZones
			.filter((z) => TIME_ZONE_AREAS.includes(z.split('/')[0]) && z.includes('/'))
			.map((z) => ({ value: z, label: z }))
	];
	let updateSettingsError = $state('');
	let isCampaignDefaultsModalVisible = $state(false);

	onMount(async () => {
		showIsLoading();
		try {
			await refreshDisplayMode();
			await refreshSettings();
		} finally {
			loaded = true;
			hideIsLoading();
		}
	});

	async function refreshDisplayMode() {
		try {
			const res = immediateResponseHandler(await api.option.get('display_mode'));
			if (res.success && res.data.value) {
				currentDisplayMode = res.data.value;
				displayMode.setMode(res.data.value);
			}
		} catch (e) {
			console.error('failed to refresh display mode', e);
		}
	}

	async function setDisplayMode(mode) {
		try {
			showIsLoading();
			const res = await api.option.set('display_mode', mode);
			if (res.success) {
				currentDisplayMode = mode;
				displayMode.setMode(mode);
				addToast('Display mode updated', 'Success');
				displayModeError = '';
			} else {
				displayModeError = res.error || 'Failed to update display mode';
			}
		} catch (e) {
			console.error('failed to set display mode', e);
			displayModeError = 'Failed to update display mode';
		} finally {
			hideIsLoading();
		}
	}

	async function refreshSettings() {
		try {
			const res = immediateResponseHandler(await api.option.get('max_file_upload_size_mb'));
			if (res.success) {
				formValues.maxFileSize = res.data.value;
			} else {
				throw res.error;
			}
			const resRepeat = immediateResponseHandler(await api.option.get('repeat_offender_months'));
			if (resRepeat.success) {
				formValues.repeatOffenderMonths = resRepeat.data.value;
			} else {
				throw resRepeat.error;
			}
			const resZone = immediateResponseHandler(await api.option.get('time_zone'));
			if (resZone.success) {
				formValues.timeZone = resZone.data.value ?? '';
			} else {
				throw resZone.error;
			}
		} catch (err) {
			console.error(err);
		}
	}

	const onClickUpdateSettings = async () => {
		updateSettingsError = '';
		try {
			const res = await api.option.set('max_file_upload_size_mb', formValues.maxFileSize);
			if (!res.success) {
				updateSettingsError = res.error;
				return;
			}
			const resRepeat = await api.option.set(
				'repeat_offender_months',
				formValues.repeatOffenderMonths
			);
			if (!resRepeat.success) {
				updateSettingsError = resRepeat.error;
				return;
			}
			const resZone = await api.option.set('time_zone', formValues.timeZone ?? '');
			if (!resZone.success) {
				updateSettingsError = resZone.error;
				return;
			}
			addToast('Settings updated', 'Success');
		} catch (e) {
			addToast('Failed to update settings', 'Error');
			console.error('failed to update settings', e);
		}
	};
</script>

{#if loaded}
<div class="flex flex-wrap gap-6">
	<SettingsCard title="Display Mode" description="Choose which features are shown.">
		<div class="mt-2 space-y-4">
			<div class="space-y-3">
				<RadioOption
					checked={currentDisplayMode === DISPLAY_MODE.WHITEBOX}
					label="Phishing Simulation"
					onchange={() => setDisplayMode(DISPLAY_MODE.WHITEBOX)}
				/>
				<RadioOption
					checked={currentDisplayMode === DISPLAY_MODE.BLACKBOX}
					label="Red Team Phishing"
					onchange={() => setDisplayMode(DISPLAY_MODE.BLACKBOX)}
				/>
				<RadioOption
					checked={currentDisplayMode === DISPLAY_MODE.ALL}
					label="Show All"
					onchange={() => setDisplayMode(DISPLAY_MODE.ALL)}
				/>
				<p class="text-gray-600 dark:text-gray-300 text-sm transition-colors duration-200">
					Read about the difference between <a
						class="pc-focus rounded-sm text-cta-blue dark:text-highlight-blue underline hover:no-underline"
						href="https://phishing.club/blog/phishing-simulation-vs-red-team-phishing/"
						target="_blank"
						rel="noopener noreferrer">phishing simulation and red team phishing</a
					>
				</p>
			</div>
			<FormError message={displayModeError} />
		</div>
	</SettingsCard>

	<SettingsCard
		title="General Settings"
		description="Upload limits, how long repeat offenders are remembered and the time zone of dates the server prints."
	>
		<Form onsubmit={onClickUpdateSettings} fullWidth>
			<TextField required width="full" type="number" min="1" bind:value={formValues.maxFileSize}
				>Upload max file size (MB)</TextField
			>
			<TextField
				required
				width="full"
				type="number"
				min={1}
				max={1000}
				bind:value={formValues.repeatOffenderMonths}>Repeat offender memory (months)</TextField
			>
			<TextFieldSelect
				id="timeZone"
				size="full"
				options={timeZoneOptions}
				bind:value={formValues.timeZone}
				toolTipText="Campaign report dates and the date and dateUnix template functions in emails and pages use this zone. Programs and scheduling keep their own zone."
				>Time zone</TextFieldSelect
			>
			<FormError message={updateSettingsError} />
			<div class="mt-6 flex justify-end">
				<FormButton size={'large'}>Save Changes</FormButton>
			</div>
		</Form>
	</SettingsCard>

	<SettingsCard
		title="Campaign Defaults"
		description="Values a new campaign starts with, such as when it closes and is anonymized. Companies can set their own."
	>
		<div class="mt-2">
			<CampaignDefaultsStatus modalVisible={isCampaignDefaultsModalVisible} />
		</div>
		{#snippet footer()}
			<FormButton size="medium" onclick={() => (isCampaignDefaultsModalVisible = true)}
				>Configure</FormButton
			>
		{/snippet}
	</SettingsCard>
</div>
<CampaignDefaultsModal bind:visible={isCampaignDefaultsModalVisible} isGlobal />
{/if}
