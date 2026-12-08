// Sets dark mode before the portal renders: the light or dark picked with
// the toggle in this browser, else the browser setting. Kept as a file on the
// app origin so the CSP script-src 'self' allows it.
(function () {
	try {
		const stored = localStorage.getItem('theme-mode');
		const prefersDark = window.matchMedia('(prefers-color-scheme: dark)').matches;
		if (stored === 'dark' || (stored !== 'light' && prefersDark)) {
			document.documentElement.classList.add('dark');
			document.documentElement.style.backgroundColor = '#111827';
		}
	} catch (e) {
		// ignore errors
	}
})();
