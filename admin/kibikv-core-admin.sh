#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_CORE_BIN=$KIBIKV_BIN_DIR/kibikv-core
if [[ ! -e "$KIBIKV_CORE_BIN" && ! -L "$KIBIKV_CORE_BIN" ]]; then
    for legacy in kibikv-dashboard codis-dashboard; do
        if [[ -x "$KIBIKV_BIN_DIR/$legacy" || -L "$KIBIKV_BIN_DIR/$legacy" ]]; then
            KIBIKV_CORE_BIN=$KIBIKV_BIN_DIR/$legacy
            break
        fi
    done
fi
KIBIKV_ADMIN_TOOL_BIN=$KIBIKV_BIN_DIR/kibikv-admin
if [[ ! -e "$KIBIKV_ADMIN_TOOL_BIN" && ! -L "$KIBIKV_ADMIN_TOOL_BIN" && -x "$KIBIKV_BIN_DIR/codis-admin" ]]; then
    KIBIKV_ADMIN_TOOL_BIN=$KIBIKV_BIN_DIR/codis-admin
fi
KIBIKV_CORE_PID_FILE=$KIBIKV_BIN_DIR/kibikv-core.pid
if [[ ! -e "$KIBIKV_CORE_PID_FILE" && ! -L "$KIBIKV_CORE_PID_FILE" ]]; then
    for legacy in kibikv-dashboard codis-dashboard; do
        if [[ -f "$KIBIKV_BIN_DIR/$legacy.pid" || -L "$KIBIKV_BIN_DIR/$legacy.pid" ]]; then
            KIBIKV_CORE_PID_FILE=$KIBIKV_BIN_DIR/$legacy.pid
            break
        fi
    done
fi

KIBIKV_CORE_LOG_FILE=$KIBIKV_LOG_DIR/kibikv-core.log
KIBIKV_CORE_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-core.out

KIBIKV_CORE_CONF_FILE=$KIBIKV_CONF_DIR/core.toml
if [[ ! -e "$KIBIKV_CORE_CONF_FILE" && ! -L "$KIBIKV_CORE_CONF_FILE" ]]; then
    KIBIKV_CORE_CONF_FILE=$KIBIKV_CONF_DIR/dashboard.toml
fi

echo $KIBIKV_CORE_CONF_FILE

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


case $1 in
start)
    echo  "starting kibikv-core ... "
    if [ -f "$KIBIKV_CORE_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_CORE_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_CORE_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_CORE_BIN" "--config=${KIBIKV_CORE_CONF_FILE}" \
    "--log=$KIBIKV_CORE_LOG_FILE" "--log-level=INFO" "--pidfile=$KIBIKV_CORE_PID_FILE" > "$KIBIKV_CORE_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_CORE_BIN" "--config=${KIBIKV_CORE_CONF_FILE}" \
    "--log-level=DEBUG" "--pidfile=$KIBIKV_CORE_PID_FILE"
    ;;
stop)
    echo "stopping kibikv-core ... "
    if [ ! -f "$KIBIKV_CORE_PID_FILE" ]
    then
      echo "no kibikv-core to stop (could not find file $KIBIKV_CORE_PID_FILE)"
    else
      kill -2 $(cat "$KIBIKV_CORE_PID_FILE")
      echo STOPPED
    fi
    exit 0
    ;;
stop-forced)
    echo "stopping kibikv-core ... "
    if [ ! -f "$KIBIKV_CORE_PID_FILE" ]
    then
      echo "no kibikv-core to stop (could not find file $KIBIKV_CORE_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_CORE_PID_FILE")
      rm "$KIBIKV_CORE_PID_FILE"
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
remove-lock)
    # 集群、协调地址、revision 和确认参数均显式传入，交给 admin 校验。
    shift
    exec "$KIBIKV_ADMIN_TOOL_BIN" -v --remove-lock "$@"
    ;;
*)
    echo "Usage: $0 {start|start-foreground|stop|stop-forced|restart|remove-lock --product=NAME --etcd=URL --expected-revision=REV --confirm}" >&2

esac
