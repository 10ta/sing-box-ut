# BASH_ENV of the mambo workflow: a step that fails, or sets REPORT, repeats
# the end of its output as annotations, which can be read without a login.
# GitHub cuts an annotation at 4 KiB.
unset BASH_ENV
mambo_log=$(mktemp)
exec 3>&1 > >(tee "$mambo_log") 2>&1
mambo_tee=$!
mambo_report() {
  local status=$? kind=notice text part i size from count
  exec >&3 2>&3
  wait "$mambo_tee" || true
  [ "$status" = 0 ] || kind=error
  if [ "$status" != 0 ] || [ -n "${REPORT:-}" ]; then
    size=$(wc -c < "$mambo_log")
    for ((i = 4; i > 0; i--)); do
      from=$((size - i * 3000)) count=3000
      [ $((from + 3000)) -gt 0 ] || continue
      [ "$from" -ge 0 ] || { count=$((from + 3000)); from=0; }
      # Not tail | head: head leaves early, and where SIGPIPE is ignored, as in
      # a workflow step, tail then fails and takes the step with it.
      part=$(dd if="$mambo_log" bs=3000 iflag=skip_bytes,count_bytes skip="$from" count="$count" status=none)
      text=${part//'%'/%25}
      text=${text//$'\r'/}
      printf '::%s title=output %s::%s\n' "$kind" "$((5 - i))" "${text//$'\n'/%0A}"
    done
  fi
  exit "$status"
}
trap mambo_report EXIT
