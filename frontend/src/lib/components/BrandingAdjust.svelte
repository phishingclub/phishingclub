<script>
	// Compact adjustment controls for a branding image: fit, size, background and
	// position. Uses the app's TextFieldSelect so the dropdowns match the rest of
	// the settings UI. Emits 'input' live while dragging the size slider so the
	// preview updates, and 'change' when a value is committed so it can be saved.
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';

	let {
		display = {},
		disabled = false,
		oninput = undefined,
		onchange = undefined,
		onreset = undefined
	} = $props();

	// unique id prefix so several instances on the page do not clash
	const uid = Math.random().toString(36).slice(2, 8);

	const fitOptions = [
		{ value: 'contain', label: 'Contain' },
		{ value: 'cover', label: 'Cover' },
		{ value: 'fill', label: 'Stretch' }
	];
	const backgroundOptions = [
		{ value: 'none', label: 'Transparent' },
		{ value: 'light', label: 'Light' },
		{ value: 'dark', label: 'Dark' }
	];
	const positionXOptions = [
		{ value: 'left', label: 'Left' },
		{ value: 'center', label: 'Center' },
		{ value: 'right', label: 'Right' }
	];
	const positionYOptions = [
		{ value: 'top', label: 'Top' },
		{ value: 'center', label: 'Center' },
		{ value: 'bottom', label: 'Bottom' }
	];

	let fit = $state('contain');
	let scale = $state(100);
	let background = $state('none');
	let positionX = $state('center');
	let positionY = $state('center');

	// keep the controls in sync with the incoming settings
	$effect.pre(() => {
		sync(display);
	});
	function sync(d) {
		fit = d.fit || 'contain';
		scale = d.scale ?? 100;
		background = d.background || 'none';
		positionX = d.positionX || 'center';
		positionY = d.positionY || 'center';
	}

	const current = () => ({ fit, scale: Number(scale), background, positionX, positionY });
	const live = () => oninput?.(current());
	const commit = () => onchange?.(current());
	const selectChanged = () => {
		live();
		commit();
	};

	const labelClass =
		'text-sm font-semibold text-slate-500 dark:text-gray-400 mb-1 transition-colors duration-200';
</script>

<div class="mt-3 space-y-1">
	<div class="grid grid-cols-2 gap-3">
		<TextFieldSelect
			id="{uid}-fit"
			size="full"
			bind:value={fit}
			options={fitOptions}
			{disabled}
			onSelect={selectChanged}>Fit</TextFieldSelect
		>
		<TextFieldSelect
			id="{uid}-bg"
			size="full"
			bind:value={background}
			options={backgroundOptions}
			{disabled}
			onSelect={selectChanged}>Background</TextFieldSelect
		>
		<TextFieldSelect
			id="{uid}-px"
			size="full"
			bind:value={positionX}
			options={positionXOptions}
			{disabled}
			onSelect={selectChanged}>Horizontal</TextFieldSelect
		>
		<TextFieldSelect
			id="{uid}-py"
			size="full"
			bind:value={positionY}
			options={positionYOptions}
			{disabled}
			onSelect={selectChanged}>Vertical</TextFieldSelect
		>
	</div>

	<label class="flex flex-col pt-1">
		<span class={labelClass}>Size {scale}%</span>
		<input
			type="range"
			min="25"
			max="200"
			step="5"
			bind:value={scale}
			oninput={live}
			onchange={commit}
			{disabled}
			class="w-full accent-cta-blue dark:accent-highlight-blue"
		/>
	</label>

	<div class="flex justify-end pt-1">
		<button
			type="button"
			{disabled}
			onclick={() => onreset?.()}
			class="text-sm font-semibold text-cta-blue dark:text-highlight-blue hover:underline disabled:opacity-50 transition-colors duration-200"
		>
			Reset adjustments
		</button>
	</div>
</div>
