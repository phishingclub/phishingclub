<script>
	let { id = 'jitter-slider', valueMin = $bindable(), valueMax = $bindable(), children } = $props();
	if (valueMin === undefined) valueMin = 0;
	if (valueMax === undefined) valueMax = 0;

	// jitter options: symmetric jitter (applied randomly as positive or negative)
	const jitterOptions = [
		{ value: 0, label: 'No jitter' },
		{ value: 1, label: '±1 min' },
		{ value: 2, label: '±2 min' },
		{ value: 5, label: '±5 min' },
		{ value: 10, label: '±10 min' },
		{ value: 15, label: '±15 min' },
		{ value: 20, label: '±20 min' },
		{ value: 30, label: '±30 min' },
		{ value: 45, label: '±45 min' },
		{ value: 60, label: '±60 min' },
		{ value: 90, label: '±90 min' },
		{ value: 120, label: '±120 min' }
	];

	let selectedIndex = $state(0); // default to "no jitter"
	let initialized = $state(false);

	// initialize from incoming values when component first loads
	// this runs once on mount to detect existing jitter values
	$effect.pre(() => {
		if (!initialized && valueMax > 0 && valueMin === -valueMax) {
			const index = jitterOptions.findIndex((opt) => opt.value === valueMax);
			if (index >= 0) {
				selectedIndex = index;
				initialized = true;
			}
		}
	});

	function handleInput(event) {
		selectedIndex = parseInt(event.currentTarget.value);
		const jitter = jitterOptions[selectedIndex].value;
		valueMin = -jitter;
		valueMax = jitter;
		if (!initialized) {
			initialized = true;
		}
	}
</script>

<div class="pt-4 pb-6">
	<div class="flex flex-col gap-2">
		<label
			for={id}
			class="font-semibold text-slate-600 dark:text-gray-400 py-1 transition-colors duration-200"
		>
			{#if children}{@render children()}{:else}Jitter{/if}

			<span class="italic font-normal">
				({jitterOptions[selectedIndex].label})
			</span>
		</label>
		<div class="flex items-center">
			<input
				{id}
				type="range"
				min="0"
				max="11"
				bind:value={selectedIndex}
				oninput={handleInput}
				aria-valuetext={jitterOptions[selectedIndex].label}
				class="w-full sm:w-96 h-2 bg-gray-200 dark:bg-gray-700 rounded-lg appearance-none cursor-pointer [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:w-4 [&::-webkit-slider-thumb]:h-4 [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-cta-blue [&::-webkit-slider-thumb]:cursor-pointer hover:[&::-webkit-slider-thumb]:bg-active-blue [&::-moz-range-thumb]:w-4 [&::-moz-range-thumb]:h-4 [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:bg-cta-blue [&::-moz-range-thumb]:border-0 [&::-moz-range-thumb]:cursor-pointer hover:[&::-moz-range-thumb]:bg-active-blue transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue focus-visible:ring-offset-2 dark:focus-visible:ring-highlight-blue dark:focus-visible:ring-offset-gray-800"
			/>
		</div>
	</div>
</div>
