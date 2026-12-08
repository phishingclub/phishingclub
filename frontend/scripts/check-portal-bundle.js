// Fails when the portal build holds an admin API path or the product name. The
// portal must only call the portal API and carries no product branding, so
// either one in its output means an admin module or file was bundled into it.
// Usage: node scripts/check-portal-bundle.js [build dir]
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

const root = process.argv[2] || 'build-portal';
const needles = [/\/api\/v1\//, /phishing[ ._-]?club/i];
const textFile = /\.(html|js|mjs|css|json|map|txt|svg)$/i;

const walk = (dir) =>
	readdirSync(dir).flatMap((name) => {
		const path = join(dir, name);
		return statSync(path).isDirectory() ? walk(path) : [path];
	});

let files;
try {
	files = walk(root);
} catch (e) {
	console.error(`check-portal-bundle: cannot read ${root}: ${e.message}`);
	process.exit(1);
}
if (files.length === 0) {
	console.error(`check-portal-bundle: ${root} is empty`);
	process.exit(1);
}
const hits = [];
for (const f of files) {
	if (!textFile.test(f)) continue;
	const text = readFileSync(f, 'utf8');
	for (const needle of needles) {
		if (needle.test(text)) hits.push(`${f} (${needle})`);
	}
}
if (hits.length > 0) {
	console.error('check-portal-bundle: found in:');
	for (const h of hits) console.error(`  ${h}`);
	process.exit(1);
}
console.log(`check-portal-bundle: ok, ${files.length} files checked`);
