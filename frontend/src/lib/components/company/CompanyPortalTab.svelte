<script>
	import { onMount, untrack } from 'svelte';
	import { replaceState } from '$app/navigation';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import Button from '$lib/components/Button.svelte';
	import Note from '$lib/components/Note.svelte';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import PortalPolicyStatus from '$lib/components/company/PortalPolicyStatus.svelte';
	import PortalPolicyModal from '$lib/components/modal/PortalPolicyModal.svelte';
	import PortalSSOModal from '$lib/components/modal/PortalSSOModal.svelte';
	import { policyFields } from '$lib/utils/portalPolicy.js';

	/** @type {{ company: { id: string, name: string } }} */
	let { company } = $props();

	let companyId = $derived(company?.id);

	let loaded = $state(false);
	// the stored company row, every field present, null when not set
	let stored = $state.raw(policyFields(null));
	let resolved = $state.raw(null);
	// access card form: the portal switch and the login host, picked by name
	// like the other pickers and mapped to its id
	let access = $state({ enabled: false, domainName: '' });
	let accessError = $state('');
	let isSavingAccess = $state(false);

	// portal domains this company may pick as its own host: global ones and
	// its own, not the shared login host. allPortalDomains also holds the
	// shared host
	let allPortalDomains = $state.raw([]);
	// the shared login host of the install, domainID null when none is set
	let sharedHost = $state.raw({ domainID: null, name: '' });
	let domainCheck = $state.raw(null);
	let sso = $state.raw(null);
	// SSO is on without an email domain on the shared login host
	let ssoNoEmailDomain = $state(false);

	let isPolicyModalVisible = $state(false);
	let isSSOModalVisible = $state(false);

	// at most this many domains are read to find the portal domains; the list
	// is sorted by type, so portal domains come first
	const DOMAIN_PAGE = 50;
	const DOMAIN_PAGES = 10;

	let sharedLabel = $derived(
		sharedHost.domainID ? `Shared login host (${sharedHost.name})` : ''
	);
	const hostNameOf = (id) => allPortalDomains.find((d) => d.id === id)?.name ?? '';
	// the text the picker shows for a stored row
	const pickedNameOf = (row) =>
		row.useSharedHost && sharedHost.domainID ? sharedLabel : hostNameOf(row.domainID);

	const loadPolicy = async () => {
		const [own, global] = await Promise.all([
			api.portal.policy.get(companyId),
			api.portal.policy.get(null)
		]);
		if (!own?.success) {
			addToast(own?.error ?? 'Failed to load the portal policy', 'Error');
			return;
		}
		stored = policyFields(own.data?.policy);
		resolved = own.data?.resolved ?? null;
		const sh = global?.success ? global.data?.sharedHost : null;
		sharedHost = { domainID: sh?.domainID ?? null, name: sh?.name ?? '' };
		access = { enabled: !!stored.enabled, domainName: pickedNameOf(stored) };
	};

	const loadPortalDomains = async () => {
		const found = [];
		for (let page = 1; page <= DOMAIN_PAGES; page++) {
			const res = await api.domain.getAllSubset(
				{ currentPage: page, perPage: DOMAIN_PAGE, sortBy: 'type', sortOrder: 'asc' },
				companyId
			);
			if (!res?.success) break;
			const rows = res.data?.rows ?? [];
			for (const d of rows) {
				// a login host of another company can not be picked
				if (d.type !== 'portal') continue;
				if (d.portalCompanyID && d.portalCompanyID !== companyId) continue;
				found.push(d);
			}
			// once a page holds another type, every portal domain has been read
			if (!res.data?.hasNextPage || rows.some((d) => d.type !== 'portal')) break;
		}
		found.sort((a, b) => a.name.localeCompare(b.name));
		allPortalDomains = found;
	};
	let portalDomains = $derived(allPortalDomains.filter((d) => d.id !== sharedHost.domainID));

	const loadSSO = async () => {
		const res = await api.portal.sso.get(companyId);
		if (res?.success) {
			sso = res.data?.sso ?? null;
			ssoNoEmailDomain = !!res.data?.noEmailDomainOnSharedHost;
		}
	};

	const loadAll = async () => {
		try {
			await Promise.all([loadPolicy(), loadPortalDomains(), loadSSO()]);
			// the domains may arrive after the policy
			access.domainName = pickedNameOf(stored);
			pickNewHost();
		} catch (e) {
			console.error('failed to load the company portal', e);
			addToast('Failed to load the company portal', 'Error');
		} finally {
			loaded = true;
		}
	};

	// a portal domain just made from this tab is picked as login host, unsaved,
	// when the company has none. The id is read once and taken off the URL.
	const pickNewHost = () => {
		const url = new URL(window.location.href);
		const id = url.searchParams.get('newHost');
		if (!id) return;
		url.searchParams.delete('newHost');
		replaceState(url, {});
		if (stored.domainID || stored.useSharedHost) return;
		const name = allPortalDomains.find((d) => d.id === id && d.id !== sharedHost.domainID)?.name;
		if (name) access.domainName = name;
	};

	onMount(loadAll);

	// the shared registrable domain warning of the picked host
	let checkSeq = 0;
	const checkDomain = async (domainID) => {
		const seq = ++checkSeq;
		if (!domainID) {
			domainCheck = null;
			return;
		}
		const res = await api.portal.domainCheck(companyId, domainID);
		if (seq !== checkSeq) return;
		domainCheck = res?.success ? res.data : null;
	};

	// the login host choices: none, the shared login host when one is set,
	// then the own portal domains by name
	const hostOptions = (domains, shared) => [
		{ value: '', label: 'None' },
		...(shared ? [shared] : []),
		...domains.map((d) => d.name)
	];
	let domainOptions = $derived(hostOptions(portalDomains, sharedLabel));
	let accessUsesShared = $derived(!!sharedLabel && access.domainName === sharedLabel);
	let accessDomainID = $derived(
		accessUsesShared ? '' : (portalDomains.find((d) => d.name === access.domainName)?.id ?? '')
	);
	// the domain the picked choice serves on
	let pickedHostID = $derived(accessUsesShared ? sharedHost.domainID : accessDomainID);
	let hasHost = $derived(!!pickedHostID);
	$effect.pre(() => {
		if (loaded) {
			const hostID = pickedHostID;
			untrack(() => checkDomain(hostID));
		}
	});
	// the host in use as stored, own or shared
	// names allPortalDomains so the link shows once the domains have loaded
	let storedHost = $derived(
		allPortalDomains.find((d) => d.id === resolved?.loginDomainID)?.name ||
			(resolved?.loginDomainID === sharedHost.domainID ? sharedHost.name : '')
	);
	let isActive = $derived(!!resolved?.enabled && !!resolved?.loginDomainID);
	// typed text that names no choice; only the None option clears the host
	let accessHostUnknown = $derived(!!access.domainName && !hasHost);
	// the portal can only be on with a login host. Only once loaded, as the
	// host name is known after the domains arrive
	$effect.pre(() => {
		if (loaded && !access.domainName && access.enabled) access.enabled = false;
	});
	let accessDirty = $derived(
		!accessHostUnknown &&
			(access.enabled !== !!stored.enabled ||
				(accessDomainID || null) !== (stored.domainID ?? null) ||
				accessUsesShared !== !!stored.useSharedHost)
	);

	const onSaveAccess = async () => {
		accessError = '';
		if (accessHostUnknown) {
			accessError = 'Pick a login host from the list';
			return;
		}
		isSavingAccess = true;
		try {
			// own host or the shared one, never both
			const res = await api.portal.policy.upsert(companyId, {
				...stored,
				enabled: access.enabled && hasHost,
				domainID: accessDomainID || null,
				useSharedHost: accessUsesShared ? true : null
			});
			if (!res?.success) {
				accessError = res?.error ?? 'Failed to save';
				return;
			}
			addToast('Portal access saved', 'Success');
			await Promise.all([loadPolicy(), loadSSO()]);
		} catch (e) {
			console.error('failed to save portal access', e);
			addToast('Failed to save portal access', 'Error');
		} finally {
			isSavingAccess = false;
		}
	};

	const onPolicySaved = () => loadPolicy();
	const sharedList = (c) => {
		const shown = (c?.sharedWith ?? []).join(', ');
		const more = (c?.sharedCount ?? 0) - (c?.sharedWith?.length ?? 0);
		return more > 0 ? `${shown} and ${more} more` : shown;
	};
</script>

{#if loaded}
	<div class="flex flex-wrap gap-6">
		<SettingsCard title="Portal Access" widthClass="w-full lg:w-[34rem]">
			<div class="text-sm flex flex-wrap items-center gap-x-2 gap-y-1" id="portal-access-status">
				<span class="text-gray-500 dark:text-gray-400">Status</span>
				{#if isActive}
					<StatusBadge tone="success">On</StatusBadge>
					{#if storedHost}
						<a
							id="portal-open-link"
							href="https://{storedHost}/"
							target="_blank"
							rel="noopener noreferrer"
							class="pc-focus rounded-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
							>https://{storedHost}/</a
						>
					{/if}
				{:else}
					<StatusBadge tone="neutral">Off</StatusBadge>
				{/if}
			</div>
			<form class="flex flex-col flex-1 mt-2" onsubmit={(e) => {
				e.preventDefault();
				onSaveAccess();
			}}>
				<TextFieldSelect
					id="portal-login-host"
					size="full"
					options={domainOptions}
					bind:value={access.domainName}
					error={accessHostUnknown}
					toolTipText="An own portal domain, one company per host, or the shared login host. Use a dedicated domain that no campaign, proxy or website uses."
					>Login host</TextFieldSelect
				>
				<div class="-mt-1 mb-2">
					<a
						href={`/domain?new=portal&company=${encodeURIComponent(companyId ?? '')}`}
						class="pc-focus rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
						>New portal domain</a
					>
				</div>
				{#if domainCheck?.sharedCount > 0}
					<Note boxed tone="warning" class="mb-2" id="portal-shared-domain-warning">
						Shares {domainCheck.registrableDomain} with {sharedList(domainCheck)}.
					</Note>
				{/if}
				<div id="portal-access-enabled">
					<SelectSquare
						label="Portal"
						options={[
							{ label: 'On', value: true },
							{ label: 'Off', value: false }
						]}
						disabled={isSavingAccess || !hasHost}
						bind:value={access.enabled}
					/>
					{#if !hasHost}
						<Note class="mb-2" id="portal-access-needs-host">Pick a login host first.</Note>
					{/if}
				</div>
				<FormError
					message={accessError || (accessHostUnknown ? 'Pick a login host from the list' : '')}
				/>
				<div class="mt-auto pt-6 flex justify-end">
					<FormButton size="medium" isSubmitting={isSavingAccess} disabled={!accessDirty}
						>Save</FormButton
					>
				</div>
			</form>
		</SettingsCard>

		<div class="flex flex-col gap-6 w-full sm:w-96">
			<SettingsCard widthClass="w-full" title="Portal Policy" description="What portal users see.">
				<div class="mt-2">
					<PortalPolicyStatus row={stored} {companyId} />
				</div>
				{#snippet footer()}
					<Button size="medium" onclick={() => (isPolicyModalVisible = true)}>Configure</Button>
				{/snippet}
			</SettingsCard>

			<SettingsCard widthClass="w-full flex-1" title="Single Sign-On">
				<div class="text-sm space-y-1" id="portal-sso-status">
					<div class="flex items-center gap-2">
						<span class="text-gray-500 dark:text-gray-400">Status</span>
						{#if !sso}
							<StatusBadge tone="neutral">Not configured</StatusBadge>
						{:else if sso.enabled}
							<StatusBadge tone="success">On</StatusBadge>
						{:else}
							<StatusBadge tone="neutral">Off</StatusBadge>
						{/if}
					</div>
					{#if sso?.enabled}
						<div class="flex items-center gap-2">
							<span class="text-gray-500 dark:text-gray-400">Provider</span>
							<span class="text-gray-800 dark:text-gray-200"
								>{sso.preset === 'entra' ? 'Entra ID' : 'OpenID Connect'}</span
							>
						</div>
						<div class="flex items-center gap-2">
							<span class="text-gray-500 dark:text-gray-400">SSO only</span>
							<span class="text-gray-800 dark:text-gray-200">{sso.ssoOnly ? 'Yes' : 'No'}</span>
						</div>
						{#if ssoNoEmailDomain}
							<Note id="portal-sso-no-email-domain"
								>No email domain, SSO can not start on the shared login host.</Note
							>
						{/if}
					{/if}
				</div>
				{#snippet footer()}
					<Button size="medium" onclick={() => (isSSOModalVisible = true)}>Configure</Button>
				{/snippet}
			</SettingsCard>
		</div>
	</div>

	<PortalPolicyModal bind:visible={isPolicyModalVisible} {company} onsaved={onPolicySaved} />
	<PortalSSOModal
		bind:visible={isSSOModalVisible}
		{company}
		usesSharedHost={!!stored.useSharedHost}
		onchange={loadSSO}
	/>
{/if}
