#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(cd "${KIBIKV_ADMIN}"; pwd)"

KIBIKV_BIN_DIR=$KIBIKV_ADMIN_DIR/../bin
KIBIKV_LOG_DIR=$KIBIKV_ADMIN_DIR/../log
KIBIKV_CONF_DIR=$KIBIKV_ADMIN_DIR/../config

KIBIKV_DASHBOARD_BIN=$KIBIKV_BIN_DIR/kibikv-dashboard
if [[ ! -e "$KIBIKV_DASHBOARD_BIN" && ! -L "$KIBIKV_DASHBOARD_BIN" && -x "$KIBIKV_BIN_DIR/codis-dashboard" ]]; then
    KIBIKV_DASHBOARD_BIN=$KIBIKV_BIN_DIR/codis-dashboard
fi
KIBIKV_ADMIN_TOOL_BIN=$KIBIKV_BIN_DIR/kibikv-admin
if [[ ! -e "$KIBIKV_ADMIN_TOOL_BIN" && ! -L "$KIBIKV_ADMIN_TOOL_BIN" && -x "$KIBIKV_BIN_DIR/codis-admin" ]]; then
    KIBIKV_ADMIN_TOOL_BIN=$KIBIKV_BIN_DIR/codis-admin
fi
KIBIKV_DASHBOARD_PID_FILE=$KIBIKV_BIN_DIR/kibikv-dashboard.pid
if [[ ! -e "$KIBIKV_DASHBOARD_PID_FILE" && ! -L "$KIBIKV_DASHBOARD_PID_FILE" && -f "$KIBIKV_BIN_DIR/codis-dashboard.pid" ]]; then
    KIBIKV_DASHBOARD_PID_FILE=$KIBIKV_BIN_DIR/codis-dashboard.pid
fi

KIBIKV_DASHBOARD_LOG_FILE=$KIBIKV_LOG_DIR/kibikv-dashboard.log
KIBIKV_DASHBOARD_DAEMON_FILE=$KIBIKV_LOG_DIR/kibikv-dashboard.out

KIBIKV_DASHBOARD_CONF_FILE=$KIBIKV_CONF_DIR/dashboard.toml
COORDINATOR_ETCD="{{ etcd_endpoints }}"

echo $KIBIKV_DASHBOARD_CONF_FILE

if [ ! -d "$KIBIKV_LOG_DIR" ]; then
    mkdir -p "$KIBIKV_LOG_DIR"
fi


case $1 in
start)
    echo  "starting kibikv-dashboard ... "
    if [ -f "$KIBIKV_DASHBOARD_PID_FILE" ]; then
      if kill -0 `cat "$KIBIKV_DASHBOARD_PID_FILE"` > /dev/null 2>&1; then
         echo $command already running as process `cat "$KIBIKV_DASHBOARD_PID_FILE"`.
         exit 0
      fi
    fi
    nohup "$KIBIKV_DASHBOARD_BIN" "--config=${KIBIKV_DASHBOARD_CONF_FILE}" \
    "--log=$KIBIKV_DASHBOARD_LOG_FILE" "--log-level=INFO" "--pidfile=$KIBIKV_DASHBOARD_PID_FILE" > "$KIBIKV_DASHBOARD_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_DASHBOARD_BIN" "--config=${KIBIKV_DASHBOARD_CONF_FILE}" \
    "--log-level=DEBUG" "--pidfile=$KIBIKV_DASHBOARD_PID_FILE"
    ;;
stop)
    echo "stopping kibikv-dashboard ... "
    if [ ! -f "$KIBIKV_DASHBOARD_PID_FILE" ]
    then
      echo "no kibikv-dashboard to stop (could not find file $KIBIKV_DASHBOARD_PID_FILE)"
    else
      kill -2 $(cat "$KIBIKV_DASHBOARD_PID_FILE")
      echo STOPPED
    fi
    exit 0
    ;;
stop-forced)
    echo "stopping kibikv-dashboard ... "
    if [ ! -f "$KIBIKV_DASHBOARD_PID_FILE" ]
    then
      echo "no kibikv-dashboard to stop (could not find file $KIBIKV_DASHBOARD_PID_FILE)"
    else
      kill -9 $(cat "$KIBIKV_DASHBOARD_PID_FILE")
      rm "$KIBIKV_DASHBOARD_PID_FILE"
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
    # 仅由运维者核对 --show-lock 返回的 create_revision 后手工执行。
    [[ "$2" =~ ^[1-9][0-9]*$ ]] || { echo "Expected create_revision" >&2; exit 2; }
    exec "$KIBIKV_ADMIN_TOOL_BIN" -v --remove-lock "--product={{ product_name }}" "--etcd=$COORDINATOR_ETCD" "--expected-revision=$2" --confirm
    ;;
*)
    echo "Usage: $0 {start|start-foreground|stop|stop-forced|restart|remove-lock <create_revision>}" >&2

esac
