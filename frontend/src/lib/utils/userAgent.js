/**
 * A short browser and OS label of a user agent, such as Chrome / Windows.
 * An agent with neither known gives its first 60 characters.
 * @param {string} ua
 * @returns {string}
 */
export const parseUserAgent = (ua) => {
	if (!ua) return '';
	let os = '';
	if (/Windows/.test(ua)) os = 'Windows';
	else if (/Android/.test(ua)) os = 'Android'; // Android UAs contain "Linux", must check first
	else if (/iPhone|iPad/.test(ua)) os = 'iOS'; // iOS UAs contain "Mac OS X", must check before it
	else if (/Mac OS X/.test(ua)) os = 'macOS';
	else if (/Linux/.test(ua)) os = 'Linux';
	let browser = '';
	if (/Edg\//.test(ua)) browser = 'Edge';
	else if (/OPR\/|Opera/.test(ua)) browser = 'Opera';
	else if (/Chrome\//.test(ua)) browser = 'Chrome';
	else if (/Firefox\//.test(ua)) browser = 'Firefox';
	else if (/Safari\//.test(ua)) browser = 'Safari';
	const parsed = [browser, os].filter(Boolean).join(' / ');
	return parsed || ua.substring(0, 60);
};
