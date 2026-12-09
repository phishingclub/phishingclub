<script>
	import Alert from '../Alert.svelte';
	import TextField from '../TextField.svelte';

	let {
		onClick,
		name,
		list = [],
		title = 'Delete',
		ok = 'Yes, proceed',
		isVisible = $bindable(),
		confirm = false,
		confirmWord = 'confirm',
		permanent = true,
		actionMessage = '',
		// greys and blocks the confirm button while the action cannot proceed.
		okDisabled = false,
		children
	} = $props();
	if (isVisible === undefined) isVisible = false;

	let confirmText = $state('');

	const onConfirmDelete = async () => {
		if (confirm && confirmWord !== confirmText) {
			throw `Type '${confirmWord}' to delete`;
		}

		try {
			const res = await onClick();
			if (res?.success) {
				isVisible = false;
				return res;
			}
			throw res?.error || 'Failed to delete';
		} catch (e) {
			console.error('failed to delete record', e);
			throw e;
		}
	};

	$effect.pre(() => {
		if (!isVisible) {
			confirmText = '';
		}
	});
</script>

{#if isVisible}
	<Alert headline={title} {ok} {okDisabled} onConfirm={onConfirmDelete} bind:visible={isVisible}>
		<div class="space-y-6">
			<!-- Main Delete Warning -->
			<div>
				<!--
				<h3 class="text-lg font-medium text-gray-900">Delete {type}</h3>
				-->
				<p class="mt-2 text-gray-600 dark:text-gray-400">
					{#if actionMessage}
						{actionMessage}
						{#if name?.length > 30}
							<br />
						{/if}
						<span class="font-medium text-gray-900 dark:text-gray-300 break-words">"{name}"</span>?
					{:else}
						Are you sure you want to delete
						{#if name?.length > 30}
							<br />
						{/if}
						<span class="font-medium text-gray-900 dark:text-gray-300 break-words">"{name}"</span>?
					{/if}
				</p>
			</div>

			<!-- Impact Section -->
			{#if list.length}
				<div class="bg-gray-50 dark:bg-gray-800/40 rounded-lg p-4 transition-colors duration-200">
					<p class="font-medium text-gray-900 dark:text-gray-300 mb-3">Side effects:</p>
					<ul class="space-y-2 ml-4 list-disc text-gray-600 dark:text-gray-400">
						{#each list as line}
							<li>{line}</li>
						{/each}
					</ul>
				</div>
			{/if}

			<!-- extra details a caller wants shown above the confirm -->
			{@render children?.()}

			<!-- Confirmation Input -->
			{#if confirm}
				<div class="mt-2">
					<TextField
						bind:value={confirmText}
						required
						id="confirmDelete"
						onkeydown={(e) => {
							const ele = /** @type {HTMLInputElement} */ (e.target);
							ele.setCustomValidity('');
						}}
					>
						Type '{confirmWord}' to confirm deletion
					</TextField>
				</div>
			{/if}

			{#if permanent}
				<p class="text-red-700 dark:text-red-300 font-medium">This action cannot be undone.</p>
			{/if}
		</div>
	</Alert>
{/if}
