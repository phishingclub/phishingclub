// The toast after a report PDF download, shared by the campaign and program pages.
import { addToast } from '$lib/store/toast';

/** @param {import('$lib/api/client.js').ApiResponse} res */
export const reportResult = (res) => {
	if (res.success || res.statusCode === 401) return;
	if (res.statusCode === 429) {
		// one report per company is made at a time
		addToast(res.error || 'Report is being made, try again soon', 'Warning');
	} else if (res.statusCode === 403 || res.statusCode === 404) {
		addToast('Report not available', 'Warning');
	} else {
		addToast(res.error && res.statusCode < 500 ? res.error : 'Download failed', 'Error');
	}
};
