<script>
	// Where to add the allow listing in Microsoft Defender, with the link to
	// Microsoft's documentation
	import { DEFENDER_URL, ALLOW_LISTING_DOCS_URL } from '$lib/utils/allowListing.js';

	let { linkClass = '' } = $props();

	const labelCls = 'text-sm font-semibold text-pc-darkblue dark:text-white';
</script>

<div class="text-sm">
	<p class={labelCls}>Where to add these</p>
	<ol class="mt-1 list-decimal ml-6 space-y-1">
		<li>
			Go to <a href={DEFENDER_URL} target="_blank" rel="noopener noreferrer" class={linkClass}
				>Microsoft Defender Advanced Delivery</a
			>
		</li>
		<li>Select the <b>Phishing simulation</b> tab</li>
		<li>Click <b>Add</b> or <b>Edit</b> to configure a third party phishing simulation</li>
		<li>
			Enter the values above in the <b>Domain</b>, <b>Sending IP</b> and
			<b>Simulation URLs to allow</b> fields
		</li>
	</ol>
	<p class="mt-2">
		See the <a href={ALLOW_LISTING_DOCS_URL} target="_blank" rel="noopener noreferrer" class={linkClass}
			>Microsoft documentation</a
		> for details.
	</p>
</div>
