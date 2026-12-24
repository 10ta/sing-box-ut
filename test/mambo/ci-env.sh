# BASH_ENV of the mambo workflow: a step that fails, or sets REPORT, repeats
# the end of its output as annotations, which can be read without a login.
# GitHub cuts an annotation at 4 KiB.
unset BASH_ENV
mambo_log=$(mktemp)
exec 3>&1 > >(tee "$mambo_log") 2>&1
mambo_tee=$!
mambo_report() {
  local status=$? kind=notice text part i
  exec >&3 2>&3
  wait "$mambo_tee" || true
  [ "$status" = 0 ] || kind=error
  if [ "$status" != 0 ] || [ -n "${REPORT:-}" ]; then
    for ((i = 4; i > 0; i--)); do
      part=$(tail -c $((i * 3000)) "$mambo_log" | head -c 3000)
      [ $(((i - 1) * 3000)) -lt "$(wc -c < "$mambo_log")" ] || continue
      [ $((i * 3000)) -le "$(wc -c < "$mambo_log")" ] ||
        part=$(head -c $(($(wc -c < "$mambo_log") - (i - 1) * 3000)) "$mambo_log")
      text=${part//'%'/%25}
      text=${text//$'\r'/}
      printf '::%s title=output %s::%s\n' "$kind" "$((5 - i))" "${text//$'\n'/%0A}"
    done
  fi
  exit "$status"
}
trap mambo_report EXIT
