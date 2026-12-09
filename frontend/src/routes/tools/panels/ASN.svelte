<script>
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import TextField from '$lib/components/TextField.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import Button from '$lib/components/Button.svelte';
	import SettingsCard from '$lib/components/SettingsCard.svelte';

	let query = $state('');
	let isSubmitting = $state(false);
	let lookupError = $state('');
	let results = $state(null);
	let mode = $state('search'); // 'ip' when the query was an IP address
	let asnAvailable = $state(true);
	let searchTimer = null;

	onMount(async () => {
		const res = await api.geoip.getMetadata();
		if (res.success && res.data) {
			asnAvailable = !!res.data.asn_available;
		}
		// on failure leave asnAvailable true, a failed lookup will surface the reason
	});

	const isIP = (s) => {
		const v = s.trim();
		return /^(\d{1,3}\.){3}\d{1,3}$/.test(v) || v.includes(':');
	};

	async function run(q) {
		isSubmitting = true;
		lookupError = '';
		try {
			let res;
			if (isIP(q)) {
				mode = 'ip';
				res = await api.ipdata.lookupASN(q);
			} else {
				mode = 'search';
				res = await api.ipdata.searchASN(q, 50);
			}
			if (!res.success) {
				lookupError = res.error || 'failed to look up ASN';
				return;
			}
			if (mode === 'ip' && res.data && res.data.available === false) {
				asnAvailable = false;
			}
			results = res.data?.results || [];
		} catch (error) {
			lookupError = 'an error occurred while looking up the ASN';
			console.error('asn lookup error:', error);
		} finally {
			isSubmitting = false;
		}
	}

	// search live as the user types a name or number, but leave IPs for Enter or
	// the button since a partial IP is not meaningful
	function handleInput() {
		clearTimeout(searchTimer);
		const q = query.trim();
		lookupError = '';
		if (q === '' || isIP(q)) {
			results = null;
			return;
		}
		searchTimer = setTimeout(() => run(q), 200);
	}

	function handleLookup() {
		clearTimeout(searchTimer);
		const q = query.trim();
		if (!q) {
			lookupError = 'please enter an IP, ASN number, or name';
			return;
		}
		run(q);
	}

	function handleKey(event) {
		if (event.key === 'Enter') {
			handleLookup();
			return;
		}
		handleInput();
	}
</script>

<div class="flex flex-wrap gap-6">
	<SettingsCard title="ASN Lookup" description="Look up the network operator for an IP, ASN or name." widthClass="w-full max-w-2xl">
		<div class="space-y-4">
			<div class="flex items-end gap-2">
				<div class="flex-1 min-w-0">
					<TextField
						type="text"
						width="full"
						bind:value={query}
						placeholder="IP, ASN or name"
						onkeyup={handleKey}
					>
						Search
					</TextField>
				</div>
				<Button
					size={'large'}
					css="!min-w-0 w-auto shrink-0 px-5 mb-2 py-2.5 border border-transparent"
					onclick={handleLookup}
					disabled={isSubmitting}
				>
					{#if isSubmitting}Looking up...{:else}Lookup{/if}
				</Button>
			</div>

			<FormError message={lookupError} />

			<div class="text-sm text-gray-500 dark:text-gray-400 transition-colors duration-200">
				Data from
				<a
					href="https://github.com/ipverse/asn-ip"
					target="_blank"
					rel="noopener noreferrer"
					class="pc-focus rounded-sm text-cta-blue dark:text-highlight-blue hover:underline"
				>
					ipverse/asn-ip
				</a>
			</div>

			{#if !asnAvailable}
				<div
					class="p-3 rounded-md bg-yellow-50 dark:bg-yellow-900/20 transition-colors duration-200"
				>
					<p class="text-sm font-medium text-yellow-700 dark:text-yellow-300">
						No ASN data downloaded. Enable it in
						<a class="underline" href="/settings#ipdata">Settings, IP Data</a>.
					</p>
				</div>
			{:else if results !== null}
				{#if results.length > 0}
					<div
						class="p-3 rounded-md bg-green-50 dark:bg-green-900/20 transition-colors duration-200 space-y-1"
					>
						{#each results as r (r.asn)}
							<p class="text-sm font-medium text-green-700 dark:text-green-300">
								<strong>AS{r.asn}</strong>
								{r.name || r.handle}{#if r.country}
									· {r.country}{/if}{#if r.handle}
									<span class="opacity-70"> · {r.handle}</span>{/if}
							</p>
						{/each}
					</div>
				{:else}
					<div
						class="p-3 rounded-md bg-yellow-50 dark:bg-yellow-900/20 transition-colors duration-200"
					>
						<p class="text-sm font-medium text-yellow-700 dark:text-yellow-300">
							{mode === 'ip' ? 'No match' : 'No results'}
						</p>
					</div>
				{/if}
			{/if}
		</div>
	</SettingsCard>
</div>
