<script>
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import Button from '$lib/components/Button.svelte';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';
	import PortalPolicyStatus from '$lib/components/company/PortalPolicyStatus.svelte';
	import PortalPolicyModal from '$lib/components/modal/PortalPolicyModal.svelte';
	import PortalBranding from '$lib/components/company/PortalBranding.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import ToolTip from '$lib/components/ToolTip.svelte';

	let loaded = $state(false);
	let row = $state(null);
	let isPolicyModalVisible = $state(false);

	// the shared login host, domainID null when none is set
	let sharedHost = $state({ domainID: null, name: '', companies: 0 });
	// global portal domains that no company uses as its own host
	let sharedChoices = $state([]);
	let sharedName = $state('');
	let sharedError = $state('');
	let isSavingShared = $state(false);

	// at most this many domains are read to find the portal domains; the list
	// is sorted by type, so portal domains come first
	const DOMAIN_PAGE = 50;
	const DOMAIN_PAGES = 10;

	const applyView = (data) => {
		row = data?.policy ?? null;
		const sh = data?.sharedHost;
		sharedHost = { domainID: sh?.domainID ?? null, name: sh?.name ?? '', companies: sh?.companies ?? 0 };
		sharedName = sharedHost.name;
	};

	const loadPolicy = async () => {
		const res = await api.portal.policy.get(null);
		if (res?.success) applyView(res.data);
	};

	const loadSharedChoices = async () => {
		const found = [];
		for (let page = 1; page <= DOMAIN_PAGES; page++) {
			const res = await api.domain.getAllSubset({
				currentPage: page,
				perPage: DOMAIN_PAGE,
				sortBy: 'type',
				sortOrder: 'asc'
			});
			if (!res?.success) break;
			const rows = res.data?.rows ?? [];
			for (const d of rows) {
				if (d.type === 'portal' && !d.companyID && !d.portalCompanyID) found.push(d);
			}
			if (!res.data?.hasNextPage || rows.some((d) => d.type !== 'portal')) break;
		}
		found.sort((a, b) => a.name.localeCompare(b.name));
		sharedChoices = found;
	};

	const load = async () => {
		try {
			await Promise.all([loadPolicy(), loadSharedChoices()]);
		} catch (e) {
			console.error('failed to load the portal policy', e);
		} finally {
			loaded = true;
		}
	};

	onMount(load);

	let sharedOptions = $derived([{ value: '', label: 'None' }, ...sharedChoices.map((d) => d.name)]);
	let sharedPickedID = $derived(sharedChoices.find((d) => d.name === sharedName)?.id ?? null);
	let sharedUnknown = $derived(!!sharedName && !sharedPickedID);
	let sharedDirty = $derived(
		!sharedUnknown && (sharedPickedID ?? null) !== (sharedHost.domainID ?? null)
	);

	const onSaveShared = async () => {
		sharedError = '';
		if (sharedUnknown) {
			sharedError = 'Pick a domain from the list';
			return;
		}
		isSavingShared = true;
		try {
			const res = await api.portal.sharedHost.set(sharedPickedID);
			if (!res?.success) {
				sharedError = res?.error ?? 'Failed to save';
				return;
			}
			applyView(res.data);
			addToast('Shared login host saved', 'Success');
		} catch (e) {
			console.error('failed to save the shared login host', e);
			addToast('Failed to save the shared login host', 'Error');
		} finally {
			isSavingShared = false;
		}
	};
</script>

{#if loaded}
	<div class="flex flex-wrap gap-6">
		<SettingsCard
			title="Default Portal Policy"
			description="What portal users see. A company can set its own."
		>
			<div class="mt-2">
				<PortalPolicyStatus {row} />
			</div>
			{#snippet footer()}
				<Button size="medium" onclick={() => (isPolicyModalVisible = true)}
					>Configure</Button
				>
			{/snippet}
		</SettingsCard>

		<SettingsCard title="Shared Login Host">
			<form class="flex flex-col flex-1" onsubmit={(e) => {
					e.preventDefault();
					onSaveShared(e);
				}} id="portal-shared-host">
				<TextFieldSelect
					id="portal-shared-host-domain"
					size="full"
					options={sharedOptions}
					bind:value={sharedName}
					error={sharedUnknown}
					toolTipText="One login host for companies without their own. Global portal domains that no company uses are listed."
					>Domain</TextFieldSelect
				>
				{#if sharedHost.domainID}
					<p class="text-sm text-slate-600 dark:text-gray-300 -mt-1" id="portal-shared-host-companies">
						Used by {sharedHost.companies}
						{sharedHost.companies === 1 ? 'company' : 'companies'}
					</p>
				{/if}
				<FormError
					message={sharedError || (sharedUnknown ? 'Pick a domain from the list' : '')}
				/>
				<div class="mt-auto pt-6 flex justify-end">
					<Button
						size="medium"
						type="submit"
						disabled={isSavingShared || !sharedDirty}>Save</Button
					>
				</div>
			</form>
		</SettingsCard>
	</div>

	<div class="mt-10">
		<div class="mb-4 flex items-center gap-2" id="portal-branding-heading">
			<SubHeadline>Portal branding</SubHeadline>
			<ToolTip
				>The look of every company portal unless the company sets its own. The admin login look is
				under the Branding tab.</ToolTip
			>
		</div>
		<PortalBranding companyId={null} />
	</div>
	<PortalPolicyModal bind:visible={isPolicyModalVisible} isGlobal onsaved={loadPolicy} />
{/if}
