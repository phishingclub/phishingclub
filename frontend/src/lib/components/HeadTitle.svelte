<script>
	let { title = '' } = $props();
</script>

<svelte:head>
	<title>{title ?? ''} - Phishing Club</title>
</svelte:head>
