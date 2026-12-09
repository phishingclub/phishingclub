<script>
	import { fade } from 'svelte/transition';
	import { cubicOut } from 'svelte/easing';
	import { onMount, onDestroy } from 'svelte';
	import { goto } from '$app/navigation';
	import { menu, topMenu } from '$lib/consts/navigation';
	import { shouldHideMenuItem } from '$lib/utils/common';
	import { AppStateService } from '$lib/service/appState';
	import { get } from 'svelte/store';
	import { displayMode, showFor, isShown } from '$lib/store/displayMode';

	const appState = AppStateService.instance;
	// external
	let { visible = $bindable(), toggleChangeCompanyModal = () => {} } = $props();
	if (visible === undefined) visible = false;

	// local state
	let searchQuery = $state('');
	let selectedIndex = $state(0);
	let searchInput = $state.raw();

	let allItems = $state.raw([]);

	// build searchable items from navigation
	const buildSearchableItems = () => {
		const items = [];
		// items follow the display mode the same way the menus do
		const mode = get(displayMode);
		const shown = (item) => isShown(showFor(item), mode);

		// add all routes from menu structure
		menu.forEach((section) => {
			if (!shown(section)) return;
			section.items.forEach((item) => {
				if (!shouldHideMenuItem(item) && shown(item)) {
					items.push({
						label: item.label,
						route: item.route,
						category: section.label
					});
				}
			});
		});

		// add top menu items
		topMenu.forEach((item) => {
			if (!shouldHideMenuItem(item) && shown(item)) {
				if (item.external) {
					items.push({
						label: item.label,
						url: item.route,
						category: 'Account',
						external: true
					});
				} else {
					items.push({
						label: item.label,
						route: item.route,
						category: 'Account'
					});
				}
			}
		});

		// add special pages not in main navigation
		items.push({
			label: 'Orphaned Recipients',
			route: '/recipient/orphaned/',
			category: 'Recipients'
		});

		items.push({
			label: 'Recipient Groups',
			route: '/recipient/group/',
			category: 'Recipients'
		});

		items.push({
			label: 'System Update',
			route: '/settings/update/',
			category: 'Settings'
		});

		// add the settings for the company currently being viewed
		const context = appState.getContext();
		if (appState.isCompanyContext() && context.companyID) {
			items.push({
				label: 'Company Settings',
				route: `/company/${context.companyID}`,
				category: context.companyName || 'Company'
			});
		}

		// add actions (not navigation)
		items.push({
			label: 'Switch Company',
			action: 'changeCompany',
			category: 'Account'
		});

		// add development mode links (open in new window)
		if (import.meta.env.DEV) {
			items.push({
				label: 'Database',
				url: 'http://localhost:8101',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Mailbox',
				url: 'http://localhost:8102',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Logs',
				url: 'http://localhost:8103',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Stats',
				url: 'http://localhost:8104',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Test Page',
				url: 'http://localhost:8107',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Keycloak',
				url: 'http://keycloak.test:8108',
				category: 'Development',
				external: true
			});

			items.push({
				label: 'Bait Box (local)',
				url: 'https://localhost:8113',
				category: 'Development',
				external: true
			});
		}

		return items;
	};

	// filter items based on search query
	const filterItems = (query) => {
		if (!query.trim()) {
			return allItems.slice(0, 10); // show first 10 items when no query
		}

		const lowercaseQuery = query.toLowerCase();
		const filtered = allItems.filter(
			(item) =>
				item.label.toLowerCase().includes(lowercaseQuery) ||
				item.category.toLowerCase().includes(lowercaseQuery)
		);

		// sort by relevance - exact matches first, then starts with, then contains
		return filtered
			.sort((a, b) => {
				const aLabel = a.label.toLowerCase();
				const bLabel = b.label.toLowerCase();

				if (aLabel === lowercaseQuery) return -1;
				if (bLabel === lowercaseQuery) return 1;
				if (aLabel.startsWith(lowercaseQuery)) return -1;
				if (bLabel.startsWith(lowercaseQuery)) return 1;
				return 0;
			})
			.slice(0, 10); // limit to 10 results
	};

	// handle keyboard events
	const handleKeydown = (e) => {
		if (!visible) return;

		switch (e.key) {
			case 'Escape':
				close();
				break;
			case 'ArrowDown':
				e.preventDefault();
				selectedIndex = Math.min(selectedIndex + 1, filteredItems.length - 1);
				break;
			case 'ArrowUp':
				e.preventDefault();
				selectedIndex = Math.max(selectedIndex - 1, 0);
				break;
			case 'Enter':
				e.preventDefault();
				if (filteredItems[selectedIndex]) {
					navigateToItem(filteredItems[selectedIndex]);
				}
				break;
		}
	};

	// global keyboard shortcut handler
	const handleGlobalKeydown = (e) => {
		if (e.ctrlKey && e.key === 'p') {
			e.preventDefault();
			open();
		}
	};

	// navigate to selected item or execute action
	const navigateToItem = (item) => {
		if (item.route) {
			goto(item.route);
			close();
		} else if (item.action === 'changeCompany') {
			toggleChangeCompanyModal();
			close();
		} else if (item.external && item.url) {
			window.open(item.url, '_blank', 'noopener,noreferrer');
			close();
		}
	};

	// open command palette
	const open = () => {
		visible = true;
		allItems = buildSearchableItems();
		searchQuery = '';
		selectedIndex = 0;

		// focus search input after DOM update
		setTimeout(() => {
			if (searchInput) {
				searchInput.focus();
			}
		}, 10);
	};

	// close command palette
	const close = () => {
		visible = false;
		searchQuery = '';
		selectedIndex = 0;
	};

	// handle search input changes
	const filteredItems = $derived(filterItems(searchQuery));

	$effect.pre(() => {
		selectedIndex = Math.min(selectedIndex, Math.max(0, filteredItems.length - 1));
	});

	onMount(() => {
		// add global keyboard listener
		document.addEventListener('keydown', handleGlobalKeydown);
	});

	onDestroy(() => {
		document.removeEventListener('keydown', handleGlobalKeydown);
	});
</script>

{#if visible}
	<div
		transition:fade={{ duration: 150 }}
		class="fixed inset-0 bg-overlay/[0.92] z-[56]"
	></div>
	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
	<div
		class="fixed inset-0 z-[57] flex items-start justify-center pt-16 sm:pt-20"
		onclick={(e) => {
			if (e.target === e.currentTarget) close();
		}}
		onkeydown={handleKeydown}
		role="dialog"
		aria-modal="true"
		aria-label="Command palette"
		tabindex="-1"
	>
		<div
			class="bg-white dark:bg-gray-800 rounded-lg shadow-2xl w-full max-w-lg mx-3 sm:mx-4 overflow-hidden transition-colors duration-200"
			role="presentation"
		>
			<!-- search input -->
			<div class="p-4 border-b border-gray-200 dark:border-gray-700 transition-colors duration-200">
				<input
					bind:this={searchInput}
					bind:value={searchQuery}
					type="text"
					placeholder="Search pages..."
					aria-label="Search pages"
					class="w-full h-10 px-3 bg-grayblue-light dark:bg-gray-900/60 border border-gray-300 dark:border-gray-700 text-slate-800 dark:text-gray-200 placeholder:text-slate-500 dark:placeholder:text-gray-400 rounded-lg focus:outline-none focus:border-cta-blue focus:ring-2 focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 transition-colors duration-200"
				/>
			</div>

			<!-- results list -->
			<!-- the height cuts a row in half so it is clear the list scrolls -->
			<div class="max-h-[20.5rem] overflow-y-auto">
				{#if filteredItems.length === 0}
					<div
						class="p-4 text-center text-gray-500 dark:text-gray-400 transition-colors duration-200"
					>
						No pages found
					</div>
				{:else}
					{#each filteredItems as item, index}
						<button
							type="button"
							class="w-full px-4 py-3 text-left border-l-2 hover:bg-gray-50 dark:hover:bg-gray-700 flex items-center justify-between gap-3 transition-colors duration-200 {selectedIndex ===
							index
								? 'bg-blue-50 dark:bg-blue-900/30 border-cta-blue dark:border-highlight-blue'
								: 'border-transparent'}"
							onclick={() => navigateToItem(item)}
							onmouseenter={() => (selectedIndex = index)}
						>
							<span
								class="min-w-0 truncate text-gray-900 dark:text-gray-100 font-medium transition-colors duration-200"
							>
								{item.label}
								{#if item.external}
									<span class="text-xs text-gray-500 dark:text-gray-400 ml-1">↗</span>
								{/if}
							</span>
							{#if item.category && item.category !== item.label}
								<span
									class="shrink-0 text-xs text-gray-500 dark:text-gray-400 transition-colors duration-200"
								>
									{item.category}
								</span>
							{/if}
						</button>
					{/each}
				{/if}
			</div>
			<div
				class="hidden sm:block px-4 py-2 border-t border-gray-200 dark:border-gray-700 text-xs text-gray-500 dark:text-gray-400 transition-colors duration-200"
			>
				Enter to open, arrows to move, Esc to close
			</div>
		</div>
	</div>
{/if}
