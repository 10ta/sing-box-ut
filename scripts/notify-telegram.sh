#!/usr/bin/env bash
# Send the build summary to Telegram. Reads everything from the environment:
#   TG_BOT_TOKEN, TG_CHAT_ID       without them nothing is sent
#   NEEDS                          the calling job's needs as JSON (toJSON(needs));
#                                  gives every variable below that is not set itself
#   LATE=1                         after a release: report the packages attached to
#                                  it (Android, macOS), not the release
#   EVENT, REPO_URL, RUN_URL
#   MODE                           release | candidate | backfill | test
#   PROMOTED                       candidate: true | false (main moved)
#   RELEASE_TAG, UPSTREAM_REF, LX_REF, SUBJECT, ISSUE_URL
#   R_TEST, R_BINARIES, R_INTEROP, R_ANDROID, R_WINDOWS_CLIENT, R_MACOS, R_DASHBOARD,
#   R_PROMOTE, R_RELEASE, R_ATTACH_ANDROID, R_ATTACH_MACOS   job results
#   MACOS_WANTED, MACOS_BUILT      architectures asked for and built ("amd64 arm64"):
#                                  R_MACOS cannot tell which one failed
#   DRY_RUN=1                      print the message instead of sending it
# Telegram HTML formatting: unlike its Markdown, version strings such as
# 1.15.0-alpha.13 need no escaping there. Free text is escaped below.
set -euo pipefail

needs() { jq -r "$1 // empty" <<< "${NEEDS:-null}"; }
: "${MODE:=$(needs .resolve.outputs.mode)}"
: "${PROMOTED:=$(needs .promote.outputs.promoted)}"
: "${RELEASE_TAG:=$(needs .resolve.outputs.release_tag)}"
: "${UPSTREAM_REF:=$(needs .resolve.outputs.upstream_ref)}"
: "${LX_REF:=$(needs .resolve.outputs.lx_ref)}"
: "${SUBJECT:=$(needs .resolve.outputs.subject)}"
: "${ISSUE_URL:=$(needs .report.outputs.issue_url)}"
: "${R_TEST:=$(needs .test.result)}"
: "${R_BINARIES:=$(needs .binaries.result)}"
: "${R_INTEROP:=$(needs .interop.result)}"
: "${R_ANDROID:=$(needs .android.result)}"
: "${R_WINDOWS_CLIENT:=$(needs '."windows-client".result')}"
: "${R_MACOS:=$(needs .macos.result)}"
: "${R_DASHBOARD:=$(needs .dashboard.result)}"
: "${R_PROMOTE:=$(needs .promote.result)}"
: "${R_RELEASE:=$(needs .release.result)}"
: "${R_ATTACH_ANDROID:=$(needs '."attach-android".result')}"
: "${R_ATTACH_MACOS:=$(needs '."attach-macos".result')}"
: "${MACOS_WANTED:=$(needs '(.resolve.outputs.macos // "[]" | fromjson | join(" "))')}"
: "${MACOS_BUILT:=$(needs '([.macos.outputs // {} | to_entries[] | select(.value == "true") | .key] | join(" "))')}"

html() { sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' <<< "$1"; }

icon() {
  case $1 in
    success) echo "✅" ;;
    failure) echo "❌" ;;
    cancelled) echo "🚫" ;;
    *) echo "⏭" ;;
  esac
}

# The run's packages that end up in the release after it was published: attached
# (added) or not (failed). In a backfill also the Windows client.
added=(); failed=()
package() { # NAME BUILD_RESULT ATTACH_RESULT
  case $2 in ""|skipped) return 0 ;; esac
  if [ "$2" = success ] && [ "$3" = success ]; then added+=("$1"); else failed+=("$1"); fi
}
[ "$MODE" != backfill ] || package "Windows 客户端" "$R_WINDOWS_CLIENT" "$R_RELEASE"
package APK "$R_ANDROID" "$R_ATTACH_ANDROID"
mac_missing=0
case $R_MACOS in
  ""|skipped) ;;
  *)
    for arch in $MACOS_WANTED; do
      case " $MACOS_BUILT " in
        *" $arch "*) package "macOS $arch" success "$R_ATTACH_MACOS" ;;
        *) failed+=("macOS $arch"); mac_missing=1 ;;
      esac
    done
    if [ "$mac_missing" = 0 ]; then R_MACOS=success; else R_MACOS=failure; fi ;;
esac
join() { local IFS="、"; echo "$*"; }
# The dashboard is not backfilled: without it the dashboard-pages branch keeps
# the previous one, and the title says so.
dash_note=""
[ "${R_DASHBOARD:-skipped}" = success ] || dash_note="，面板未更新"
# What a release says about the clients: Android and macOS follow on their own.
published() { # TITLE
  if [ "${R_WINDOWS_CLIENT:-skipped}" = success ]; then
    title="✅ <b>$1</b>"
  else
    title="⚠️ <b>$1</b>，Windows 客户端之后自动补"
  fi
  title+="，APK 和 macOS 包编好后自动附上"
  [ -z "$dash_note" ] || title="${title/✅/⚠️}$dash_note"
}

core_ok=1
for result in "$R_TEST" "$R_BINARIES" "$R_INTEROP"; do
  [ "$result" = success ] || core_ok=0
done

late=${LATE:-}
[ "$MODE" != test ] || late=
[ "$MODE" != backfill ] || late=1

case ${late:+late}$MODE in
  late*)
    if [ ${#added[@]} != 0 ]; then
      title="📦 <b>已补上</b>：$(join "${added[@]}")"
      [ ${#failed[@]} = 0 ] || title+="；$(join "${failed[@]}")没成功，之后自动重试"
    elif [ ${#failed[@]} != 0 ]; then
      title="⚠️ <b>没编成</b>：$(join "${failed[@]}")，之后自动重试"
    else
      echo "notify-telegram: no late package in this run, nothing to report"
      exit 0
    fi ;;
  candidate)
    if [ "$core_ok" = 0 ] || [ "$R_PROMOTE" = failure ]; then
      title="❌ <b>自动更新失败</b>（main 未受影响）"
    elif [ "${PROMOTED:-}" = false ]; then
      title="⏭ <b>自动更新推迟</b>：main 有新提交，明天重试"
    elif [ "$R_RELEASE" != success ]; then
      title="❌ <b>已更新 main，但发布失败</b>"
    else
      published "已自动更新并发布"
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
    else
      published "已发布"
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

jobs=
line() { # RESULT NAME: jobs that did not run are left out of a late report
  [ -n "$late" ] && { [ -z "$1" ] || [ "$1" = skipped ]; } && return 0
  jobs+="$(icon "$1") $2
"
}
if [ -z "$late" ]; then
  line "$R_TEST" "单元测试"
  line "$R_BINARIES" "Linux / Windows 二进制"
  line "$R_INTEROP" "Xray 互通"
fi
if [ -n "$late" ] || [ "$MODE" = test ]; then
  line "$R_ANDROID" "Android APK"
  line "$R_MACOS" "macOS"
fi
if [ -z "$late" ] || [ "$MODE" = backfill ]; then
  line "$R_WINDOWS_CLIENT" "Windows 客户端 (SFW)"
fi
if [ -z "$late" ]; then
  line "$R_DASHBOARD" "面板 (dashboard)"
  [ "$MODE" != candidate ] || line "$R_PROMOTE" "晋升到 main"
  line "$R_RELEASE" "发布"
else
  line "$R_ATTACH_ANDROID" "附上 APK"
  line "$R_ATTACH_MACOS" "附上 macOS 包"
fi
jobs=${jobs%$'\n'}

links=""
[ "$R_RELEASE" != success ] && [ "$MODE" != backfill ] || links+="📥 <a href=\"$REPO_URL/releases/tag/$RELEASE_TAG\">下载页</a>  ·  "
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
