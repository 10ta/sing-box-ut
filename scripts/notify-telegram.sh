#!/usr/bin/env bash
# Send the build summary to Telegram. Reads everything from the environment:
#   TG_BOT_TOKEN, TG_CHAT_ID       without them nothing is sent
#   MODE                           release | candidate | backfill | test
#   PROMOTED                       candidate: true | false (main moved)
#   RELEASE_TAG, UPSTREAM_REF, LX_REF, SUBJECT, ISSUE_URL, EVENT, REPO_URL, RUN_URL
#   R_TEST, R_BINARIES, R_INTEROP, R_ANDROID, R_WINDOWS_CLIENT, R_MACOS, R_DASHBOARD, R_PROMOTE, R_RELEASE   job results
#   MACOS_WANTED, MACOS_BUILT      architectures asked for and built ("amd64 arm64"):
#                                  R_MACOS cannot tell which one failed
#   DRY_RUN=1                      print the message instead of sending it
# Telegram HTML formatting: unlike its Markdown, version strings such as
# 1.15.0-alpha.13 need no escaping there. Free text is escaped below.
set -euo pipefail

html() { sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' <<< "$1"; }

icon() {
  case $1 in
    success) echo "✅" ;;
    failure) echo "❌" ;;
    cancelled) echo "🚫" ;;
    *) echo "⏭" ;;
  esac
}

# What a release lacks, which the daily update backfills; and, in a backfill
# run, what it attached.
later=(); added=()
if [ "$R_ANDROID" = success ]; then added+=(APK); else later+=(APK); fi
if [ "${R_WINDOWS_CLIENT:-skipped}" = success ]; then added+=("Windows 客户端"); else later+=("Windows 客户端"); fi
mac_missing=(); mac_built=()
for arch in ${MACOS_WANTED:-}; do
  case " ${MACOS_BUILT:-} " in
    *" $arch "*) mac_built+=("macOS $arch") ;;
    *) mac_missing+=("macOS $arch") ;;
  esac
done
if [ "${R_MACOS:-skipped}" != skipped ]; then
  if [ ${#mac_missing[@]} = 0 ]; then R_MACOS=success; else R_MACOS=failure; fi
  added+=("${mac_built[@]}"); later+=("${mac_missing[@]}")
elif [ "$MODE" = candidate ]; then
  later+=("macOS 包")
fi
# A release build leaves macOS out; the update workflow builds it next.
mac_note=""
[ "$MODE" != release ] || [ "${R_MACOS:-skipped}" != skipped ] || mac_note="，macOS 包随后单独构建"
join() { local IFS="、"; echo "$*"; }
# The dashboard is not backfilled: without it the dashboard-pages branch keeps
# the previous one, and the title says so.
dash_note=""
[ "${R_DASHBOARD:-skipped}" = success ] || [ "$MODE" = backfill ] || dash_note="，面板未更新"

core_ok=1
for result in "$R_TEST" "$R_BINARIES" "$R_INTEROP"; do
  [ "$result" = success ] || core_ok=0
done

case $MODE in
  backfill)
    title="📦 <b>已补上</b>：$(join "${added[@]}")" ;;
  candidate)
    if [ "$core_ok" = 0 ] || [ "$R_PROMOTE" = failure ]; then
      title="❌ <b>自动更新失败</b>（main 未受影响）"
    elif [ "${PROMOTED:-}" = false ]; then
      title="⏭ <b>自动更新推迟</b>：main 有新提交，明天重试"
    elif [ "$R_RELEASE" != success ]; then
      title="❌ <b>已更新 main，但发布失败</b>"
    elif [ ${#later[@]} = 0 ]; then
      title="✅ <b>已自动更新并发布</b>"
    else
      title="⚠️ <b>已自动更新并发布</b>，$(join "${later[@]}")之后自动补"
    fi
    if [ -n "$dash_note" ] && [ "${PROMOTED:-}" = true ] && [ "$R_RELEASE" = success ]; then
      title="${title/✅/⚠️}$dash_note"
    fi ;;
  test)
    if [ "$core_ok" = 0 ]; then
      title="❌ <b>测试失败</b>"
    else
      title="🧪 <b>测试通过</b>（未发布）"
    fi ;;
  *)
    if [ "$core_ok" = 0 ]; then
      title="❌ <b>构建失败</b>"
    elif [ "$R_RELEASE" = failure ] || [ "$R_RELEASE" = cancelled ]; then
      title="❌ <b>发布失败</b>"
    elif [ "$R_RELEASE" != success ]; then
      title="✅ <b>构建通过</b>（未发布）"
    elif [ ${#later[@]} = 0 ]; then
      title="✅ <b>已发布</b>"
    else
      title="⚠️ <b>已发布</b>，$(join "${later[@]}")之后自动补"
    fi
    [ "$core_ok" = 0 ] || [ "$R_RELEASE" != success ] || title+=$mac_note
    if [ -n "$dash_note" ] && [ "$core_ok" = 1 ] && [ "$R_RELEASE" = success ]; then
      title="${title/✅/⚠️}$dash_note"
    fi ;;
esac

case $EVENT in
  schedule) trigger="每日更新" ;;
  push) trigger="推送" ;;
  workflow_dispatch)
    case $MODE in
      release) trigger="手动运行" ;;
      test) trigger="手动测试" ;;
      *) trigger="手动触发的更新" ;;
    esac ;;
  *) trigger=$EVENT ;;
esac

if [ "$MODE" = backfill ]; then
  jobs=""
  [ "$R_ANDROID" = skipped ] || jobs+="$(icon "$R_ANDROID") Android APK
"
  [ "${R_WINDOWS_CLIENT:-skipped}" = skipped ] || jobs+="$(icon "$R_WINDOWS_CLIENT") Windows 客户端 (SFW)
"
  [ "${R_MACOS:-skipped}" = skipped ] || jobs+="$(icon "$R_MACOS") macOS
"
  jobs+="$(icon "$R_RELEASE") 发布"
else
  jobs="$(icon "$R_TEST") 单元测试
$(icon "$R_BINARIES") Linux / Windows 二进制
$(icon "$R_INTEROP") Xray 互通
$(icon "$R_ANDROID") Android APK
$(icon "${R_WINDOWS_CLIENT:-skipped}") Windows 客户端 (SFW)
$(icon "${R_MACOS:-skipped}") macOS
$(icon "${R_DASHBOARD:-skipped}") 面板 (dashboard)"
  [ "$MODE" != candidate ] || jobs+="
$(icon "$R_PROMOTE") 晋升到 main"
  jobs+="
$(icon "$R_RELEASE") 发布"
fi

links=""
[ "$R_RELEASE" != success ] || links+="📥 <a href=\"$REPO_URL/releases/tag/$RELEASE_TAG\">下载页</a>  ·  "
[ -z "${ISSUE_URL:-}" ] || links+="📋 <a href=\"$ISSUE_URL\">问题详情</a>  ·  "
links+="🔗 <a href=\"$RUN_URL\">运行日志</a>"

text="$title

📦 版本  <code>$RELEASE_TAG</code>
🌿 上游  <code>$UPSTREAM_REF</code>
🧩 lx  <code>${LX_REF:0:12}</code>
📝 变化  $(html "$SUBJECT")
⚡ 触发  $trigger

$jobs

$links"

if [ "${DRY_RUN:-}" = 1 ]; then
  printf '%s\n' "$text"
  exit 0
fi
if [ -z "${TG_BOT_TOKEN:-}" ] || [ -z "${TG_CHAT_ID:-}" ]; then
  echo "notify-telegram: TG_BOT_TOKEN / TG_CHAT_ID are not set, skipping"
  exit 0
fi
curl -fsS -o /dev/null "https://api.telegram.org/bot${TG_BOT_TOKEN}/sendMessage" \
  --data-urlencode "chat_id=${TG_CHAT_ID}" \
  --data-urlencode "parse_mode=HTML" \
  --data-urlencode "disable_web_page_preview=true" \
  --data-urlencode "text=${text}"
echo "notify-telegram: sent"
