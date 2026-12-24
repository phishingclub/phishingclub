#!/bin/sh
# Get the IP address of the backend container
BACKEND_IP=$(getent hosts backend | awk '{ print $1 }')

# Update the dnsmasq configuration file
echo "address=/.test/$BACKEND_IP" > /etc/dnsmasq.conf
# labs can use *.labs.test
echo "address=/labs.test/172.20.0.150" >> /etc/dnsmasq.conf
# bait box registry and admin hosts, so pebble can validate their certificates
echo "address=/baitbox.test/172.20.0.151" >> /etc/dnsmasq.conf
# the dev domain of this machine, when it is not .test
if [ -n "$DEV_DOMAIN" ] && [ "$DEV_DOMAIN" != "test" ]; then
    echo "address=/$DEV_DOMAIN/$BACKEND_IP" >> /etc/dnsmasq.conf
    echo "address=/labs.$DEV_DOMAIN/172.20.0.150" >> /etc/dnsmasq.conf
fi
echo "BACKEND_IP=$BACKEND_IP"
echo "Loaded configuration (/etc/dnsmasq.conf):"
cat /etc/dnsmasq.conf
# Run dnsmasq in the foreground
dnsmasq -k --port=5353
