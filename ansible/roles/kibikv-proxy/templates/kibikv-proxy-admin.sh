#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_PROXY_BIN=$KIBIKV_BIN_DIR/kibikv-proxy
if [[ ! -e "$KIBIKV_PROXY_BIN" && ! -L "$KIBIKV_PROXY_BIN" && -x "$KIBIKV_BIN_DIR/codis-proxy" ]]; then
    KIBIKV_PROXY_BIN=$KIBIKV_BIN_DIR/codis-proxy
fi
KIBIKV_PROXY_PID_FILE=$KIBIKV_BIN_DIR/kibikv-proxy.pid
if [[ ! -e "$KIBIKV_PROXY_PID_FILE" && ! -L "$KIBIKV_PROXY_PID_FILE" && -f "$KIBIKV_BIN_DIR/codis-proxy.pid" ]]; then
    KIBIKV_PROXY_PID_FILE=$KIBIKV_BIN_DIR/codis-proxy.pid
fi

KIBIKV_PROXY_LOG_FILE=$KIBIKV_LOG_DIR/kibikv-proxy.log
KIBIKV_PROXY_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-proxy.out

KIBIKV_PROXY_CONF_FILE=$KIBIKV_CONF_DIR/proxy.toml

KIBIKV_DASHBOARD_ADDR="{{ dashboard_addr }}"

echo $KIBIKV_PROXY_CONF_FILE

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


case $1 in
start)
    echo  "starting kibikv-proxy ... "
    if [ -f "$KIBIKV_PROXY_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_PROXY_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_PROXY_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_PROXY_BIN" "--config=${KIBIKV_PROXY_CONF_FILE}" "--dashboard=${KIBIKV_DASHBOARD_ADDR}" \
    "--log=$KIBIKV_PROXY_LOG_FILE" "--log-level=INFO" "--ncpu=4" "--pidfile=$KIBIKV_PROXY_PID_FILE" > "$KIBIKV_PROXY_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_PROXY_BIN" "--config=${KIBIKV_PROXY_CONF_FILE}" "--dashboard=${KIBIKV_DASHBOARD_ADDR}" \
    "--log-level=DEBUG" "--pidfile=$KIBIKV_PROXY_PID_FILE"
    ;;
stop)
    echo "stopping kibikv-proxy ... "
    if [ ! -f "$KIBIKV_PROXY_PID_FILE" ]
    then
      echo "no kibikv-proxy to stop (could not find file $KIBIKV_PROXY_PID_FILE)"
    else
      kill -2 $(cat "$KIBIKV_PROXY_PID_FILE")
      echo STOPPED
    fi
    exit 0
    ;;
stop-forced)
    echo "stopping kibikv-proxy ... "
    if [ ! -f "$KIBIKV_PROXY_PID_FILE" ]
    then
      echo "no kibikv-proxy to stop (could not find file $KIBIKV_PROXY_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_PROXY_PID_FILE")
      rm "$KIBIKV_PROXY_PID_FILE"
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
    echo "Usage: $0 {start|start-foreground|stop|stop-forced|restart}" >&2

esac
