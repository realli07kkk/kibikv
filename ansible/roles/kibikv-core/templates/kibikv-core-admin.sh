#!/usr/bin/env bash

KIBIKV_ADMIN="${BASH_SOURCE-$0}"
KIBIKV_ADMIN="$(dirname "${KIBIKV_ADMIN}")"
KIBIKV_ADMIN_DIR="$(CDPATH= cd -- "${KIBIKV_ADMIN}" && pwd)" || exit 1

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
COORDINATOR_ETCD={{ etcd_endpoints | quote }}

{% set profile = kibikv_core_profile | default('development') %}
{% set etcd_file = kibikv_core_etcd_config | default('') %}
KIBIKV_ETCD_ARGS=()
{% if etcd_file %}
KIBIKV_ETCD_ARGS+=(--etcd-config={{ etcd_file | quote }})
{% endif %}
{% if profile != 'development' %}
# 候选配置、已安装配置和进程使用同一工作目录。
cd -- "$KIBIKV_ADMIN_DIR/.." || exit 1
{% for name, path in kibikv_core_environment.items() %}
export {{ name }}={{ path | quote }}
{% endfor %}
{% endif %}
check_deployment() {
    "$KIBIKV_ADMIN_TOOL_BIN" --deployment-preflight={{ profile | quote }} \
        --product={{ product_name | quote }} "--core-config=${1:-$KIBIKV_CORE_CONF_FILE}" "${KIBIKV_ETCD_ARGS[@]}"
}

# restart 先检查再停旧进程，避免仅因文件未变而跳过证书、权限等检查。
case "$1" in
    preflight) check_deployment "$2"; exit $? ;;
{% if profile != 'development' %}
    start|start-foreground|restart) check_deployment || exit 1 ;;
{% endif %}
esac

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
    nohup "$KIBIKV_CORE_BIN" "--config=${KIBIKV_CORE_CONF_FILE}" "${KIBIKV_ETCD_ARGS[@]}" \
    "--log=$KIBIKV_CORE_LOG_FILE" "--log-level=INFO" "--pidfile=$KIBIKV_CORE_PID_FILE" > "$KIBIKV_CORE_DAEMON_FILE" 2>&1 < /dev/null &
    ;;
start-foreground)
    "$KIBIKV_CORE_BIN" "--config=${KIBIKV_CORE_CONF_FILE}" "${KIBIKV_ETCD_ARGS[@]}" \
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
    "$KIBIKV_ADMIN_DIR/${0##*/}" stop
    sleep 1
    "$KIBIKV_ADMIN_DIR/${0##*/}" start
    ;;
remove-lock)
    # 仅由运维者核对 --show-lock 返回的 create_revision 后手工执行。
    [[ "$2" =~ ^[1-9][0-9]*$ ]] || { echo "Expected create_revision" >&2; exit 2; }
    if [[ -z "${KIBIKV_ETCD_ARGS[0]}" ]]; then
        KIBIKV_ETCD_ARGS+=("--etcd=$COORDINATOR_ETCD")
    else
        # Admin 不会读取 Core TOML 中的后备地址。先确认连接文件自身指定了可用端点。
        "$KIBIKV_ADMIN_TOOL_BIN" --etcd-preflight --product={{ product_name | quote }} "${KIBIKV_ETCD_ARGS[@]}" >/dev/null || exit 1
    fi
    exec "$KIBIKV_ADMIN_TOOL_BIN" -v --remove-lock --product={{ product_name | quote }} "${KIBIKV_ETCD_ARGS[@]}" "--expected-revision=$2" --confirm
    ;;
*)
    echo "Usage: $0 {preflight [FILE]|start|start-foreground|stop|stop-forced|restart|remove-lock <create_revision>}" >&2

esac
