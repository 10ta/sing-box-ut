# BASH_ENV of the manbo workflow: a step that fails repeats the end of its
# output as an annotation, which can be read without a login.
unset BASH_ENV
manbo_log=$(mktemp)
exec 3>&1 > >(tee "$manbo_log") 2>&1
manbo_tee=$!
manbo_report() {
  local status=$? text
  exec >&3 2>&3
  wait "$manbo_tee" || true
  if [ "$status" != 0 ]; then
    text=$(grep -v '^ok \|^=== \|^--- PASS' "$manbo_log" | tail -c 12000)
    text=${text//'%'/%25}
    text=${text//$'\r'/}
    printf '::error title=output::%s\n' "${text//$'\n'/%0A}"
  fi
  exit "$status"
}
trap manbo_report EXIT
