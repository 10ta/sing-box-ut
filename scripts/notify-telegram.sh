#!/usr/bin/env bash
# Send the build summary to Telegram. The title starts with ✅, nothing to do,
# or ❌, has to be fixed; there is no third kind. Reads everything from the environment:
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
#   MACOS_WANTED, MACOS_BUILT, MACOS_WAITING
#                                  architectures asked for, built, and left for later as
#                                  GitHub had no runner ("amd64 arm64"): R_MACOS cannot
#                                  tell which one failed
#   DRY_RUN=1                      print the message instead of sending it
# Telegram HTML formatting: unlike its Markdown, version strings such as
# 1.15.0-alpha.13 need no escaping there. Free text is escaped below.
set -euo pipefail

# A client whose source job failed is reported as skipped by the job after it.
both() { # JOB SOURCE_JOB -> the client's result
  needs "(.\"$2\".result | if . == \"failure\" or . == \"cancelled\" then . else null end) // .\"$1\".result"
}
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
: "${R_WINDOWS_CLIENT:=$(both windows-client windows-client-source)}"
: "${R_MACOS:=$(both macos macos-source)}"
: "${R_DASHBOARD:=$(needs .dashboard.result)}"
: "${R_PROMOTE:=$(needs .promote.result)}"
: "${R_RELEASE:=$(needs .release.result)}"
: "${R_ATTACH_ANDROID:=$(needs '."attach-android".result')}"
: "${R_ATTACH_MACOS:=$(needs '."attach-macos".result')}"
: "${MACOS_WANTED:=$(needs '(.resolve.outputs.macos // "[]" | fromjson | join(" "))')}"
: "${MACOS_BUILT:=$(needs '([.macos.outputs // {} | to_entries[] | select(.value == "true") | .key] | join(" "))')}"
: "${MACOS_WAITING:=$(needs '([.macos.outputs // {} | to_entries[] | select(.value == "waiting") | .key] | join(" "))')}"

html() { sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' <<< "$1"; }

icon() {
  case $1 in
    success) echo "✅" ;;
    failure|cancelled) echo "❌" ;; # cancelled: it ran out of time
    *) echo "⏭" ;;
  esac
}

bad() { case $1 in failure|cancelled) return 0 ;; esac; return 1; }

# The run's packages that end up in the release after it was published: attached
# (added) or not (failed). In a backfill also the Windows client.
added=(); failed=(); waiting=()
package() { # NAME BUILD_RESULT ATTACH_RESULT
  case $2 in ""|skipped) return 0 ;; esac
  if [ "$2" = success ] && [ "$3" = success ]; then added+=("$1"); else failed+=("$1"); fi
}
if [ "$MODE" = backfill ]; then
  package "Windows 客户端" "$R_WINDOWS_CLIENT" "$R_RELEASE"
else
  ! bad "$R_WINDOWS_CLIENT" || failed+=("Windows 客户端")
  ! bad "$R_DASHBOARD" || failed+=("面板")
fi
package APK "$R_ANDROID" "$R_ATTACH_ANDROID"
case $R_MACOS in
  ""|skipped) ;;
  *)
    for arch in $MACOS_WANTED; do
      case " $MACOS_BUILT | $MACOS_WAITING " in
        *" $arch "*"|"*) package "macOS $arch" success "$R_ATTACH_MACOS" ;;
        *"|"*" $arch "*) waiting+=("macOS $arch") ;;
        *) failed+=("macOS $arch") ;;
      esac
    done ;;
esac
join() { local out=$1; shift; [ $# = 0 ] || out+=$(printf '、%s' "$@"); echo "$out"; }
# What a release says about the clients: Android and macOS follow on their own.
published() { # TITLE
  local lacks=()
  [ "${R_WINDOWS_CLIENT:-skipped}" = success ] || lacks+=("Windows 客户端")
  [ "${R_DASHBOARD:-skipped}" = success ] || lacks+=("面板")
  if [ ${#lacks[@]} = 0 ]; then
    title="✅ <b>$1</b>，APK 和 macOS 包编好后自动附上"
  else
    title="❌ <b>$1，但缺$(join "${lacks[@]}")</b>，要处理"
  fi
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
    if [ ${#failed[@]} != 0 ]; then
      title="❌ <b>发布缺文件</b>：$(join "${failed[@]}")没成功，要处理"
      [ ${#added[@]} = 0 ] || title+="；已附上$(join "${added[@]}")"
    elif [ ${#added[@]} != 0 ]; then
      title="✅ <b>已附上</b>：$(join "${added[@]}")"
    else
      echo "notify-telegram: no late package in this run, nothing to report"
      exit 0
    fi ;;
  candidate)
    if [ "$core_ok" = 0 ] || [ "$R_PROMOTE" = failure ]; then
      title="❌ <b>自动更新失败</b>（main 未受影响）"
    elif [ "${PROMOTED:-}" = false ]; then
      title="✅ <b>更新通过了测试</b>，但 main 有新提交，下次在新 main 上再做"
    elif [ "$R_RELEASE" != success ]; then
      title="❌ <b>已更新 main，但发布失败</b>"
    else
      published "已自动更新并发布"
    fi ;;
  test)
    if [ "$core_ok" = 0 ] || bad "$R_ANDROID" || bad "$R_MACOS" || bad "$R_WINDOWS_CLIENT" || bad "$R_DASHBOARD"; then
      title="❌ <b>测试失败</b>"
    else
      title="✅ <b>测试通过</b>（未发布）"
    fi ;;
  *)
    if [ "$core_ok" = 0 ]; then
      title="❌ <b>构建失败</b>"
    elif [ "$R_RELEASE" = failure ] || [ "$R_RELEASE" = cancelled ]; then
      title="❌ <b>发布失败</b>"
    elif [ "$R_RELEASE" != success ] && { bad "$R_WINDOWS_CLIENT" || bad "$R_DASHBOARD"; }; then
      title="❌ <b>构建失败</b>（未发布）"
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
[ ${#waiting[@]} = 0 ] || jobs+="⏳ $(join "${waiting[@]}")：GitHub 暂时没有空闲的机器，会自动补
"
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
curl -fsS --retry 5 --retry-all-errors -o /dev/null "https://api.telegram.org/bot${TG_BOT_TOKEN}/sendMessage" \
  --data-urlencode "chat_id=${TG_CHAT_ID}" \
  --data-urlencode "parse_mode=HTML" \
  --data-urlencode "disable_web_page_preview=true" \
  --data-urlencode "text=${text}"
echo "notify-telegram: sent"
