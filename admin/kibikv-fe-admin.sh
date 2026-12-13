#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_FE_BIN=$KIBIKV_BIN_DIR/kibikv-fe
if [[ ! -e "$KIBIKV_FE_BIN" && ! -L "$KIBIKV_FE_BIN" && -x "$KIBIKV_BIN_DIR/codis-fe" ]]; then
    KIBIKV_FE_BIN=$KIBIKV_BIN_DIR/codis-fe
fi
KIBIKV_FE_PID_FILE=$KIBIKV_BIN_DIR/kibikv-fe.pid
if [[ ! -e "$KIBIKV_FE_PID_FILE" && ! -L "$KIBIKV_FE_PID_FILE" && -f "$KIBIKV_BIN_DIR/codis-fe.pid" ]]; then
    KIBIKV_FE_PID_FILE=$KIBIKV_BIN_DIR/codis-fe.pid
fi
KIBIKV_FE_ASSETS_DIR=$KIBIKV_BIN_DIR/assets

KIBIKV_FE_LOG_FILE=$KIBIKV_LOG_DIR/kibikv-fe.log
KIBIKV_FE_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-fe.out

COORDINATOR_ETCD="${KIBIKV_ETCD_ENDPOINTS:-${CODIS_ETCD_ENDPOINTS:-http://127.0.0.1:2379}}"
KIBIKV_FE_ADDR="0.0.0.0:9090"

echo "$KIBIKV_FE_ASSETS_DIR"

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


case $1 in
start)
    echo  "starting kibikv-fe ... "
    if [ -f "$KIBIKV_FE_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_FE_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_FE_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_FE_BIN" "--assets-dir=${KIBIKV_FE_ASSETS_DIR}" "--etcd=$COORDINATOR_ETCD" \
    "--log=$KIBIKV_FE_LOG_FILE" "--pidfile=$KIBIKV_FE_PID_FILE" "--log-level=INFO" "--listen=$KIBIKV_FE_ADDR" > "$KIBIKV_FE_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_FE_BIN" "--assets-dir=${KIBIKV_FE_ASSETS_DIR}" "--etcd=$COORDINATOR_ETCD" \
    "--log-level=DEBUG" "--listen=$KIBIKV_FE_ADDR"
    ;;
stop)
    echo "stopping kibikv-fe ... "
    if [ ! -f "$KIBIKV_FE_PID_FILE" ]
    then
      echo "no kibikv-fe to stop (could not find file $KIBIKV_FE_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_FE_PID_FILE")
      rm $KIBIKV_FE_PID_FILE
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
