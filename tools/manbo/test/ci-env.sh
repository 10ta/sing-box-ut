# BASH_ENV of the manbo workflow: a step that fails, or sets REPORT, repeats
# the end of its output as annotations, which can be read without a login.
# GitHub cuts an annotation at 4 KiB.
unset BASH_ENV
manbo_log=$(mktemp)
exec 3>&1 > >(tee "$manbo_log") 2>&1
manbo_tee=$!
manbo_report() {
  local status=$? kind=notice text part i
  exec >&3 2>&3
  wait "$manbo_tee" || true
  [ "$status" = 0 ] || kind=error
  if [ "$status" != 0 ] || [ -n "${REPORT:-}" ]; then
    for ((i = 4; i > 0; i--)); do
      part=$(tail -c $((i * 3000)) "$manbo_log" | head -c 3000)
      [ $(((i - 1) * 3000)) -lt "$(wc -c < "$manbo_log")" ] || continue
      [ $((i * 3000)) -le "$(wc -c < "$manbo_log")" ] ||
        part=$(head -c $(($(wc -c < "$manbo_log") - (i - 1) * 3000)) "$manbo_log")
      text=${part//'%'/%25}
      text=${text//$'\r'/}
      printf '::%s title=output %s::%s\n' "$kind" "$((5 - i))" "${text//$'\n'/%0A}"
    done
  fi
  exit "$status"
}
trap manbo_report EXIT
