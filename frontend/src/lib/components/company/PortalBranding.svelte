<script>
	import { onMount, untrack } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { API } from '$lib/api/api.js';
	import { addToast } from '$lib/store/toast';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import Button from '$lib/components/Button.svelte';
	import FileField from '$lib/components/FileField.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import FieldLabel from '$lib/components/form/FieldLabel.svelte';
	import BrandingImage from '$lib/components/BrandingImage.svelte';
	import BrandingAdjust from '$lib/components/BrandingAdjust.svelte';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';

	// portal branding of a company, or the global portal branding when
	// companyId is null. A company inherits each field and image from the
	// global portal branding, the global level from the built in look. The
	// admin branding is never inherited.
	let { companyId = null } = $props();

	const SLOT = {
		headerLogo: 'header-logo',
		loginLogo: 'login-logo',
		loginSideImage: 'login-side-image'
	};
	const SLOT_KEY = {
		'header-logo': 'headerLogo',
		'login-logo': 'loginLogo',
		'login-side-image': 'loginSideImage'
	};
	// the portal look when nothing is set, as the portal itself uses
	const BUILTIN_TITLE = 'Phishing and awareness portal';
	const BUILTIN_ACCENT = '#445ecc';
	const HEX = /^#[0-9a-fA-F]{6}$/;

	let isGlobal = $derived(!companyId);
	let loaded = $state(false);
	// what this level stores and what its portal shows
	let own = $state.raw(null);
	let resolved = $state.raw(null);
	// what a company inherits: the resolved global branding
	let inherited = $state.raw(null);
	let busy = $state({ 'header-logo': false, 'login-logo': false, 'login-side-image': false, text: false });
	// accentColor is the login color
	let textForm = $state({ title: '', accentColor: '', portalColor: '' });
	let textError = $state('');
	// local display while adjusting, so the previews follow the slider
	let displays = $state({});
	let sideHidden = $state(null);

	const load = async () => {
		const [mine, global] = await Promise.all([
			api.portal.branding.get(companyId),
			isGlobal ? null : api.portal.branding.get(null)
		]);
		if (!mine?.success) {
			addToast(mine?.error ?? 'Failed to load the portal branding', 'Error');
			return;
		}
		own = mine.data?.branding ?? null;
		resolved = mine.data?.resolved ?? null;
		inherited = global?.success ? (global.data?.resolved ?? null) : null;
		displays = { ...(resolved?.display ?? {}) };
		sideHidden = own?.loginSideImageHidden ?? null;
	};

	const syncText = () => {
		textForm = {
			title: own?.title ?? '',
			accentColor: own?.accentColor ?? '',
			portalColor: own?.portalColor ?? ''
		};
	};

	onMount(async () => {
		try {
			await load();
			syncText();
		} finally {
			loaded = true;
		}
	});

	// the value a field takes when this level does not set it
	let inheritedTitle = $derived(isGlobal ? BUILTIN_TITLE : (inherited?.title ?? BUILTIN_TITLE));
	let inheritedAccent = $derived(isGlobal ? null : (inherited?.accentColor ?? null));
	let inheritedHidden = $derived(isGlobal ? false : !!inherited?.loginSideImageHidden);
	// where an unset field comes from: the global level only when it sets it
	const sourceOf = (field, inh) =>
		!isGlobal && inh?.sources?.[field] === 'global' ? 'global' : 'built in default';
	let titleSource = $derived(sourceOf('title', inherited));
	let accentSource = $derived(sourceOf('accentColor', inherited));

	// live values for the preview: the typed title and color, else inherited
	let previewTitle = $derived(textForm.title.trim() || inheritedTitle);
	let typedAccent = $derived(textForm.accentColor.trim());
	let previewAccent = $derived(
		HEX.test(typedAccent) ? typedAccent : inheritedAccent || BUILTIN_ACCENT
	);
	let accentInvalid = $derived(typedAccent !== '' && !HEX.test(typedAccent));
	// an empty portal color takes the global portal color, else the login color
	let inheritedPortal = $derived(
		!isGlobal && inherited?.sources?.portalColor === 'global' ? inherited.portalColor : null
	);
	let portalSource = $derived(inheritedPortal ? 'the global portal color' : 'the login color');
	let typedPortal = $derived(textForm.portalColor.trim());
	let previewPortal = $derived(
		HEX.test(typedPortal) ? typedPortal : inheritedPortal || previewAccent
	);
	let portalInvalid = $derived(typedPortal !== '' && !HEX.test(typedPortal));
	let previewHidden = $derived(sideHidden ?? inheritedHidden);
	let textDirty = $derived(
		textForm.title.trim() !== (own?.title ?? '') ||
			textForm.accentColor.trim().toLowerCase() !== (own?.accentColor ?? '').toLowerCase() ||
			textForm.portalColor.trim().toLowerCase() !== (own?.portalColor ?? '').toLowerCase()
	);

	// the image a slot shows on the portal of this level, '' for none
	const imageSrc = (slot, r) =>
		r && r[SLOT_KEY[slot]] === 'custom'
			? API.instance.portal.branding.imageURL(companyId, slot, r.version)
			: '';
	const slotSource = (slot, r) => {
		const s = r?.sources?.[slot];
		if (s === 'company') return 'This company';
		if (s === 'global') return isGlobal ? 'Uploaded' : 'Global';
		return 'None';
	};
	const ownsImage = (slot, o) => o?.[SLOT_KEY[slot]] === 'custom';

	// text color with the most contrast on the accent, as the portal works it out
	const lum = (hex) => {
		const [r, g, b] = [1, 3, 5].map((i) => {
			const s = parseInt(hex.slice(i, i + 2), 16) / 255;
			return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
		});
		return 0.2126 * r + 0.7152 * g + 0.0722 * b;
	};
	const textOn = (hex) => {
		const l = lum(hex);
		return (1 + 0.05) / (l + 0.05) >= (l + 0.05) / (lum('#111827') + 0.05) ? '#ffffff' : '#111827';
	};

	const onSaveText = async () => {
		textError = '';
		if (accentInvalid || portalInvalid) {
			textError = `The ${accentInvalid ? 'login' : 'portal'} color must look like #445ecc.`;
			return;
		}
		busy.text = true;
		try {
			const res = await api.portal.branding.setText(companyId, {
				title: textForm.title.trim(),
				accentColor: textForm.accentColor.trim(),
				portalColor: textForm.portalColor.trim()
			});
			if (!res?.success) {
				textError = res?.error ?? 'Failed to save';
				return;
			}
			addToast('Portal title and colors saved', 'Success');
			await load();
			syncText();
		} catch (e) {
			console.error('failed to save portal branding text', e);
			addToast('Failed to save', 'Error');
		} finally {
			busy.text = false;
		}
	};

	const handleUpload = async (slot, event) => {
		const input = event.target;
		const file = input.files && input.files[0];
		if (!file) return;
		if (file.type !== 'image/png') {
			addToast('Only PNG images are allowed', 'Error');
			input.value = '';
			return;
		}
		busy[slot] = true;
		try {
			const res = await api.portal.branding.upload(companyId, slot, file);
			if (!res?.success) {
				addToast(res?.error || 'Failed to upload image', 'Error');
				return;
			}
			addToast('Image updated', 'Success');
			await load();
		} catch (e) {
			console.error('failed to upload portal image', e);
			addToast('Failed to upload image', 'Error');
		} finally {
			busy[slot] = false;
			input.value = '';
		}
	};

	const handleReset = async (slot) => {
		busy[slot] = true;
		try {
			const res = await api.portal.branding.reset(companyId, slot);
			if (!res?.success) {
				addToast(res?.error || 'Failed to remove image', 'Error');
				return;
			}
			addToast('Image removed', 'Success');
			await load();
		} catch (e) {
			console.error('failed to remove portal image', e);
		} finally {
			busy[slot] = false;
		}
	};

	const onAdjustInput = (slot, display) => {
		displays[slot] = display;
	};

	const onAdjustChange = async (slot, display) => {
		busy[slot] = true;
		try {
			const res = await api.portal.branding.setDisplay(companyId, slot, display);
			if (!res?.success) {
				addToast(res?.error || 'Failed to save adjustment', 'Error');
			}
			await load();
		} finally {
			busy[slot] = false;
		}
	};

	// the adjustments of a slot go back to the inherited ones
	const onAdjustReset = async (slot) => {
		busy[slot] = true;
		try {
			const res = await api.portal.branding.resetDisplay(companyId, slot);
			if (!res?.success) {
				addToast(res?.error || 'Failed to reset adjustments', 'Error');
			}
			await load();
		} finally {
			busy[slot] = false;
		}
	};

	// the side image switch saves right away, null inherits
	let savingHidden = false;
	const saveHidden = async (value) => {
		if (savingHidden || value === (own?.loginSideImageHidden ?? null)) return;
		savingHidden = true;
		busy[SLOT.loginSideImage] = true;
		try {
			const res = await api.portal.branding.setSideImageHidden(companyId, value);
			if (!res?.success) {
				addToast(res?.error || 'Failed to update image', 'Error');
			}
			await load();
		} finally {
			busy[SLOT.loginSideImage] = false;
			savingHidden = false;
		}
	};
	$effect.pre(() => {
		if (loaded && own) {
			const hidden = sideHidden;
			untrack(() => saveHidden(hidden));
		}
	});

	// the side image choice as the select shows it; default follows the level above
	const SIDE_DEFAULT = 'default';
	let sideOptions = $derived([
		{ value: SIDE_DEFAULT, label: `Default (${inheritedHidden ? 'Hidden' : 'Shown'})` },
		{ value: 'shown', label: 'Shown' },
		{ value: 'hidden', label: 'Hidden' }
	]);
	let sideChoice = $derived(sideHidden === null ? SIDE_DEFAULT : sideHidden ? 'hidden' : 'shown');
	const onSideSelect = (v) => {
		sideHidden = v === SIDE_DEFAULT ? null : v === 'hidden';
	};

	let loginSrc = $derived(imageSrc(SLOT.loginLogo, resolved));
	let sideSrc = $derived(imageSrc(SLOT.loginSideImage, resolved));
	let headerSrc = $derived(imageSrc(SLOT.headerLogo, resolved));
	let showSide = $derived(!!sideSrc && !previewHidden);

	// the portal page colors in light and dark, as the portal draws them
	const PREVIEW_MODES = [
		{ mode: 'light', bg: '#ffffff', border: '#e5e7eb', muted: '#64748b', heading: '#0b2063', input: '#ebeaf9' },
		{ mode: 'dark', bg: '#111827', border: '#374151', muted: '#9ca3af', heading: '#ffffff', input: '#1f2937' }
	];

	// the two color fields, key is the textForm field
	let colorFields = $derived([
		{
			key: 'accentColor',
			id: 'portal-branding-accent',
			label: 'Login color',
			tip: `Buttons and links on the sign in page. Text on it is picked for contrast. Empty uses ${accentSource === 'global' ? 'the global color' : 'the built in color'}.`,
			typed: typedAccent,
			shown: previewAccent,
			placeholder: inheritedAccent || BUILTIN_ACCENT,
			invalid: accentInvalid
		},
		{
			key: 'portalColor',
			id: 'portal-branding-portal-color',
			label: 'Portal color',
			tip: `Header, buttons and links after sign in. Empty uses ${portalSource}.`,
			typed: typedPortal,
			shown: previewPortal,
			placeholder: inheritedPortal || previewAccent,
			invalid: portalInvalid
		}
	]);

	const slots = [
		{ slot: 'header-logo', title: 'Header Logo', description: 'Shown in the portal header.' },
		{ slot: 'login-logo', title: 'Login Logo', description: 'Shown on the sign in page.' },
		{ slot: 'login-side-image', title: 'Login Side Image', description: 'Beside the sign in form.' }
	];
</script>

{#if loaded && resolved}
	<div id="portal-branding">
		<div class="flex flex-wrap gap-6">
			<SettingsCard title="Title and Color">
				<form class="flex flex-col flex-1" onsubmit={(e) => {
					e.preventDefault();
					onSaveText();
				}}>
					<TextField
						id="portal-branding-title"
						width="full"
						optional
						maxLength={64}
						disabled={busy.text}
						placeholder={inheritedTitle}
						toolTipText="Shown in the portal header, on the sign in page and in the browser tab. Empty uses {titleSource === 'global' ? 'the global title' : 'the built in title'}."
						bind:value={textForm.title}>Portal title</TextField
					>
					{#if textForm.title}
						<div class="-mt-1 mb-2">
							<button
								type="button"
								id="portal-branding-title-default"
								onclick={() => (textForm.title = '')}
								class="pc-focus rounded text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
								>Use default</button
							>
						</div>
					{/if}
					{#each colorFields as f (f.key)}
						<label for={f.id} class="flex"
							><FieldLabel optional toolTipText={f.tip}>{f.label}</FieldLabel></label
						>
						<div class="flex flex-wrap items-center gap-3">
							<input
								type="color"
								aria-label="Pick {f.label.toLowerCase()}"
								value={HEX.test(f.typed) ? f.typed.toLowerCase() : f.shown}
								disabled={busy.text}
								oninput={(e) => (textForm[f.key] = e.currentTarget.value)}
								class="pc-focus h-9 w-12 rounded-md border border-gray-300 dark:border-gray-700 bg-transparent cursor-pointer"
							/>
							<input
								id={f.id}
								type="text"
								maxlength="7"
								placeholder={f.placeholder}
								disabled={busy.text}
								bind:value={textForm[f.key]}
								aria-invalid={f.invalid ? 'true' : undefined}
								class="w-32 py-2 px-3 rounded-md font-mono text-sm text-slate-800 dark:text-gray-300 border bg-grayblue-light dark:bg-gray-900/60 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 transition-colors duration-200 {f.invalid
									? 'border-pc-red'
									: 'border-transparent dark:border-gray-700/60'}"
							/>
							{#if textForm[f.key]}
								<button
									type="button"
									onclick={() => (textForm[f.key] = '')}
									class="pc-focus rounded text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
									>Use default</button
								>
							{/if}
						</div>
					{/each}
					<FormError message={textError} />
					<div class="mt-auto pt-6 flex flex-wrap justify-end gap-3">
						<Button size="medium" type="submit" disabled={busy.text || !textDirty}
							>Save</Button
						>
					</div>
				</form>
			</SettingsCard>

			<!-- as wide as two image cards, so both rows end at the same edge -->
			<SettingsCard title="Login Preview" widthClass="w-full lg:w-[49.5rem]">
				<div class="grid grid-cols-1 sm:grid-cols-2 gap-3 flex-1" id="portal-branding-preview">
					{#each PREVIEW_MODES as m (m.mode)}
						<!-- fixed colors: the preview shows the portal theme, not the admin one -->
						<div
							class="rounded-md overflow-hidden h-64 flex"
							style="background:{m.bg};border:1px solid {m.border}"
							data-preview={m.mode}
							aria-label="{m.mode} preview"
						>
							<div class="flex flex-col flex-1 min-w-0 p-2">
								<div class="h-6 w-20">
									{#if loginSrc}
										<BrandingImage
											src={loginSrc}
											alt=""
											display={displays[SLOT.loginLogo]}
											boxClass="h-full w-full"
										/>
									{/if}
								</div>
								<div class="flex-1 flex flex-col justify-center px-2">
									<!-- 10px is the smallest size that keeps uppercase letters evenly spaced -->
									<p
										class="text-center text-[10px] leading-tight font-semibold uppercase truncate"
										style="color:{m.muted}"
										data-preview-title
									>
										{previewTitle}
									</p>
									<p
										class="text-center text-base font-titilium font-bold uppercase"
										style="color:{m.heading}"
									>
										Sign in
									</p>
									<div class="mt-2 space-y-1.5">
										<div class="h-3.5 rounded" style="background:{m.input}"></div>
										<div class="h-3.5 rounded" style="background:{m.input}"></div>
										<div
											class="h-4 rounded flex items-center justify-center text-[8px] font-bold uppercase"
											style="background:{previewAccent};color:{textOn(previewAccent)}"
											data-preview-button
										>
											Sign in
										</div>
									</div>
								</div>
							</div>
							{#if showSide}
								<div class="w-2/5 h-full">
									<BrandingImage
										src={sideSrc}
										alt=""
										display={displays[SLOT.loginSideImage]}
										boxClass="h-full w-full"
									/>
								</div>
							{/if}
						</div>
					{/each}
				</div>
				<p
					class="mt-3 flex items-center gap-2 text-sm text-slate-600 dark:text-gray-300"
					data-preview-portal={previewPortal}
				>
					<span
						class="inline-block h-3 w-3 rounded-sm"
						style="background:{previewPortal}"
						aria-hidden="true"
					></span>
					Portal color {previewPortal}
				</p>
			</SettingsCard>
		</div>


		<div class="flex flex-wrap gap-6 mt-6">
			{#each slots as s (s.slot)}
				{@const src = imageSrc(s.slot, resolved)}
				<SettingsCard title={s.title} description={s.description}>
					<!-- same box and height as the admin branding slots -->
					<div
						class="relative mb-2 flex h-28 items-center rounded-md border overflow-hidden {s.slot ===
						SLOT.loginSideImage
							? 'justify-center bg-gray-400 dark:bg-gray-900 border-transparent'
							: s.slot === SLOT.headerLogo
								? 'p-3 justify-center border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-800'
								: 'p-3 justify-center border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-900'}"
					>
						{#if src}
							<BrandingImage
								{src}
								alt="{s.title} preview"
								display={displays[s.slot]}
								boxClass={s.slot === SLOT.loginSideImage
									? `h-full w-full ${previewHidden ? 'opacity-30' : ''}`
									: s.slot === SLOT.headerLogo
										? 'aspect-[14/3] w-full rounded'
										: 'aspect-[5/2] h-full max-w-full'}
							/>
						{:else}
							<span class="text-sm text-gray-500 dark:text-gray-400">No image</span>
						{/if}
						{#if s.slot === SLOT.loginSideImage && src && previewHidden}
							<span
								class="absolute inset-0 flex items-center justify-center text-white text-xs font-semibold"
							>
								<span class="px-2 py-1 rounded bg-gray-900/70">Hidden</span>
							</span>
						{/if}
					</div>
					<p class="text-sm text-slate-600 dark:text-gray-300 mb-2" data-slot-source={s.slot}>
						Image: {slotSource(s.slot, resolved)}
					</p>
					<FileField
						fullWidth
						id="portal-branding-file-{s.slot}"
						accept="image/png"
						resets={false}
						disabled={busy[s.slot]}
						onchange={(e) => handleUpload(s.slot, e)}
					/>
					<BrandingAdjust
						display={displays[s.slot]}
						disabled={busy[s.slot] || !src}
						oninput={(e) => onAdjustInput(s.slot, e)}
						onchange={(e) => onAdjustChange(s.slot, e)}
						onreset={() => onAdjustReset(s.slot)}
					/>
					{#if s.slot === SLOT.loginSideImage && src}
						<div id="portal-branding-side-hidden">
							<TextFieldSelect
								id="portal-branding-side-hidden-select"
								size="full"
								options={sideOptions}
								disabled={busy[s.slot]}
								value={sideChoice}
								onSelect={onSideSelect}>Side image</TextFieldSelect
							>
						</div>
					{/if}
					{#snippet footer()}
						{#if ownsImage(s.slot, own)}
							<Button size="large" disabled={busy[s.slot]} onclick={() => handleReset(s.slot)}
								>{isGlobal ? 'Remove image' : 'Use default'}</Button
							>
						{/if}
					{/snippet}
				</SettingsCard>
			{/each}
		</div>
	</div>
{/if}
