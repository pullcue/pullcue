#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs Postgres in a Docker container named pullcue-postgres, listening on
# 127.0.0.1:5439, for the tests. Its superuser is postgres, with the password
# postgres. It has a certificate for the name localhost, from a CA of its own
# whose certificate is /certs/ca.crt in the container. Stopping it deletes
# everything in it.
#
#   dev/postgres/postgres.sh start [<version>]
#                                     start it and wait until it answers. The
#                                     version is a tag of the postgres image, and
#                                     the newest release unless it is given.
#                                     Starting it while it runs does nothing, and
#                                     fails if it runs another version
#   dev/postgres/postgres.sh stop     remove the container
#
# To point the tests at it:
# PULLCUE_TEST_POSTGRES_URL=postgres://postgres:postgres@127.0.0.1:5439/postgres
set -eu

# The newest release of Postgres.
NEWEST=19.0
NAME=pullcue-postgres
ADDR=127.0.0.1:5439

running() {
	[ -n "$(docker ps -q --filter "name=^$NAME\$")" ]
}

# answers succeeds when Postgres takes connections over TCP. While the image
# prepares the database it takes them on a socket only.
answers() {
	docker exec "$NAME" pg_isready -q -h 127.0.0.1 -U postgres >/dev/null 2>&1
}

start() {
	image=postgres:${1:-$NEWEST}
	if running; then
		runs=$(docker inspect -f '{{.Config.Image}}' "$NAME")
		if [ "$runs" != "$image" ]; then
			echo "dev/postgres/postgres.sh: $NAME runs $runs, not $image" >&2
			exit 1
		fi
	else
		# A stopped container of the same name would block docker run.
		docker rm -f -v "$NAME" >/dev/null 2>&1 || true
		# The data is thrown away, so nothing is lost by turning fsync off.
		docker run -d --name "$NAME" -p "$ADDR:5432" -e POSTGRES_PASSWORD=postgres "$image" sh -euc '
			mkdir /certs
			cd /certs
			openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=PullCue test CA" -keyout ca.key -out ca.crt
			openssl req -newkey rsa:2048 -nodes -subj "/CN=pullcue-postgres" -keyout server.key -out server.csr
			echo "subjectAltName=DNS:localhost" >server.ext
			openssl x509 -req -days 3650 -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -extfile server.ext -out server.crt
			chown postgres server.key
			chmod 600 server.key
			exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/certs/server.crt -c ssl_key_file=/certs/server.key \
				-c max_connections=500 -c fsync=off
		' >/dev/null
	fi
	i=0
	until answers; do
		i=$((i + 1))
		if [ "$i" -gt 120 ]; then
			echo "dev/postgres/postgres.sh: Postgres did not answer within 60 seconds" >&2
			docker logs --tail 20 "$NAME" >&2 || true
			exit 1
		fi
		if ! running; then
			echo "dev/postgres/postgres.sh: the container stopped" >&2
			docker logs --tail 20 "$NAME" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
}

# The image keeps the data in a volume of its own, which goes with the
# container.
stop() {
	docker rm -f -v "$NAME" >/dev/null 2>&1 || true
}

case "${1:-}" in
start) start "${2:-}" ;;
stop) stop ;;
*)
	echo "usage: dev/postgres/postgres.sh start [<version>] | stop" >&2
	exit 2
	;;
esac
