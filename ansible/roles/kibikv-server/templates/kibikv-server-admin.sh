#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_SERVER_BIN=$KIBIKV_BIN_DIR/kibikv-server
if [[ ! -e "$KIBIKV_SERVER_BIN" && ! -L "$KIBIKV_SERVER_BIN" && -x "$KIBIKV_BIN_DIR/codis-server" ]]; then
    KIBIKV_SERVER_BIN=$KIBIKV_BIN_DIR/codis-server
fi
KIBIKV_SERVER_PID_FILE={{ kibikv_server_workdir }}/redis_{{ kibikv_server_port }}.pid

KIBIKV_SERVER_LOG_FILE={{ kibikv_server_workdir }}/redis_{{ kibikv_server_port }}.log
KIBIKV_SERVER_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-server.out

KIBIKV_SERVER_CONF_FILE=$KIBIKV_CONF_DIR/valkey.conf

echo $KIBIKV_SERVER_CONF_FILE

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


# 重启时先核对服务端，防止停掉正在运行的实例后才发现产物不匹配。
if [[ "$1" == start || "$1" == restart ]]; then
    case "$("$KIBIKV_SERVER_BIN" --version)" in
        "Valkey server v=9.2.2 "*) ;;
        *) echo "Expected Valkey 9.2.2 at $KIBIKV_SERVER_BIN" >&2; exit 1 ;;
    esac
fi

case $1 in
start)
    echo  "starting kibikv-server ... "
    if [ -f "$KIBIKV_SERVER_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_SERVER_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_SERVER_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_SERVER_BIN" "${KIBIKV_SERVER_CONF_FILE}" > "$KIBIKV_SERVER_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
stop)
    echo "stopping kibikv-server ... "
    if [ ! -f "$KIBIKV_SERVER_PID_FILE" ]
    then
      echo "no kibikv-server to stop (could not find file $KIBIKV_SERVER_PID_FILE)"
    else
      kill -2 $(cat "$KIBIKV_SERVER_PID_FILE")
      echo STOPPED
    fi
    exit 0
    ;;
stop-forced)
    echo "stopping kibikv-server ... "
    if [ ! -f "$KIBIKV_SERVER_PID_FILE" ]
    then
      echo "no kibikv-server to stop (could not find file $KIBIKV_SERVER_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_SERVER_PID_FILE")
      rm "$KIBIKV_SERVER_PID_FILE"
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
    echo "Usage: $0 {start|stop|stop-forced|restart}" >&2

esac
