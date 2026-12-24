#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_CONSOLE_BIN=$KIBIKV_BIN_DIR/kibikv-console
if [[ ! -e "$KIBIKV_CONSOLE_BIN" && ! -L "$KIBIKV_CONSOLE_BIN" ]]; then
    for legacy in kibikv-fe codis-fe; do
        if [[ -x "$KIBIKV_BIN_DIR/$legacy" || -L "$KIBIKV_BIN_DIR/$legacy" ]]; then
            KIBIKV_CONSOLE_BIN=$KIBIKV_BIN_DIR/$legacy
            break
        fi
    done
fi
KIBIKV_CONSOLE_PID_FILE=$KIBIKV_BIN_DIR/kibikv-console.pid
if [[ ! -e "$KIBIKV_CONSOLE_PID_FILE" && ! -L "$KIBIKV_CONSOLE_PID_FILE" ]]; then
    for legacy in kibikv-fe codis-fe; do
        if [[ -f "$KIBIKV_BIN_DIR/$legacy.pid" || -L "$KIBIKV_BIN_DIR/$legacy.pid" ]]; then
            KIBIKV_CONSOLE_PID_FILE=$KIBIKV_BIN_DIR/$legacy.pid
            break
        fi
    done
fi
KIBIKV_CONSOLE_ASSETS_DIR=$KIBIKV_BIN_DIR/assets

KIBIKV_CONSOLE_LOG_FILE=$KIBIKV_LOG_DIR/kibikv-console.log
KIBIKV_CONSOLE_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-console.out

COORDINATOR_ETCD="${KIBIKV_ETCD_ENDPOINTS:-${CODIS_ETCD_ENDPOINTS:-http://127.0.0.1:2379}}"
KIBIKV_CONSOLE_ADDR="0.0.0.0:9090"

echo "$KIBIKV_CONSOLE_ASSETS_DIR"

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


case $1 in
start)
    echo  "starting kibikv-console ... "
    if [ -f "$KIBIKV_CONSOLE_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_CONSOLE_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_CONSOLE_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_CONSOLE_BIN" "--assets-dir=${KIBIKV_CONSOLE_ASSETS_DIR}" "--etcd=$COORDINATOR_ETCD" \
    "--log=$KIBIKV_CONSOLE_LOG_FILE" "--pidfile=$KIBIKV_CONSOLE_PID_FILE" "--log-level=INFO" "--listen=$KIBIKV_CONSOLE_ADDR" > "$KIBIKV_CONSOLE_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_CONSOLE_BIN" "--assets-dir=${KIBIKV_CONSOLE_ASSETS_DIR}" "--etcd=$COORDINATOR_ETCD" \
    "--log-level=DEBUG" "--listen=$KIBIKV_CONSOLE_ADDR"
    ;;
stop)
    echo "stopping kibikv-console ... "
    if [ ! -f "$KIBIKV_CONSOLE_PID_FILE" ]
    then
      echo "no kibikv-console to stop (could not find file $KIBIKV_CONSOLE_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_CONSOLE_PID_FILE")
      rm $KIBIKV_CONSOLE_PID_FILE
      echo STOPPED
    fi
    exit 0
    ;;
restart)
    shift
    "$0" stop
    sleep 1
    "$0" start
    ;;
*)
    echo "Usage: $0 {start|start-foreground|stop|restart}" >&2

esac
