<script>
	import TextField from '$lib/components/TextField.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import Button from '$lib/components/Button.svelte';
	import SettingsCard from '$lib/components/SettingsCard.svelte';

	let ipAddress = $state('');
	let isSubmitting = $state(false);
	let lookupError = $state('');
	let lookupResult = $state(null);
	// same height as the input and sits on its baseline row
	const lookupButtonCss = '!min-w-0 w-auto shrink-0 px-5 mb-2 py-2.5 border border-transparent';

	async function handleGeoIPLookup() {
		if (!ipAddress.trim()) {
			lookupError = 'please enter an ip address';
			return;
		}
		isSubmitting = true;
		lookupError = '';
		lookupResult = null;
		try {
			const response = await fetch(`/api/v1/geoip/lookup?ip=${encodeURIComponent(ipAddress)}`, {
				method: 'GET',
				credentials: 'include'
			});
			if (!response.ok) {
				const errorData = await response.json();
				lookupError = errorData.message || 'failed to lookup ip address';
				return;
			}
			const data = await response.json();
			lookupResult = data.data;
		} catch (error) {
			lookupError = 'an error occurred while looking up the ip address';
			console.error('geoip lookup error:', error);
		} finally {
			isSubmitting = false;
		}
	}

	function handleKeyPress(event) {
		if (event.key === 'Enter') handleGeoIPLookup();
	}
</script>

<div class="flex flex-wrap gap-6">
	<SettingsCard title="Geo IP Lookup" description="Look up the country for an IP address." widthClass="w-full max-w-2xl">
		<div class="space-y-4">
			<div class="flex items-end gap-2">
				<div class="flex-1 min-w-0">
					<TextField
						type="text"
						width="full"
						bind:value={ipAddress}
						placeholder="e.g., 8.8.8.8"
						onkeydown={handleKeyPress}
						disabled={isSubmitting}
					>
						IP Address
					</TextField>
				</div>
				<Button
					size={'large'}
					css={lookupButtonCss}
					onclick={handleGeoIPLookup}
					disabled={isSubmitting}
				>
					{#if isSubmitting}Looking up...{:else}Lookup{/if}
				</Button>
			</div>

			<FormError message={lookupError} />

			<div class="text-sm text-gray-500 dark:text-gray-400 transition-colors duration-200">
				Data from
				<a
					href="https://github.com/ipverse/rir-ip"
					target="_blank"
					rel="noopener noreferrer"
					class="pc-focus rounded-sm text-cta-blue dark:text-highlight-blue hover:underline"
				>
					ipverse/rir-ip
				</a>
			</div>

			{#if lookupResult}
				<div
					class="p-3 rounded-md transition-colors duration-200 {lookupResult.found
						? 'bg-green-50 dark:bg-green-900/20'
						: 'bg-yellow-50 dark:bg-yellow-900/20'}"
				>
					{#if lookupResult.found}
						<p class="text-sm font-medium text-green-700 dark:text-green-300">
							<strong>Country:</strong> {lookupResult.country_code}
						</p>
					{:else}
						<p class="text-sm font-medium text-yellow-700 dark:text-yellow-300">No match</p>
					{/if}
				</div>
			{/if}
		</div>
	</SettingsCard>
</div>
