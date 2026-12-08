#!/bin/bash
# Watch build of the company portal for the dev backend: every change rebuilds
# the app and copies it into PORTAL_SYNC_DIR (see vite.portal.watch.config.js).
# the frontend service installs the dependencies, wait for them
until [ -x "node_modules/.bin/vite" ]; do
	echo "waiting for node_modules"
	sleep 5
done
while true; do
	npm run dev-portal
	echo "Process crashed! Restarting in 10 seconds..."
	sleep 10
done
