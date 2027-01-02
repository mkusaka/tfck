#!/usr/bin/env bash
# Check every affected root module and annotate the pull request. See action.yml.
set -euo pipefail
tfck=$1
roots=.
if [[ -n "$TFCK_BASE" ]]; then
  roots=$("$tfck" affected "$TFCK_DIRECTORY" --base "$TFCK_BASE")
fi
if [[ -z "$roots" ]]; then
  echo 'No Terraform root module is affected.'
  exit 0
fi
status=0
places=()
keep=
if [[ "$TFCK_PROVIDER_VALIDATION" == rpc ]]; then keep=yes; fi
while IFS= read -r root; do
  path=$TFCK_DIRECTORY/$root
  places+=("./$path")
  echo "::group::tfck init $path"
  # Without modules and schemas the static checks still run, and count what is missing.
  if [[ "$TFCK_INIT" == true ]] && ! "$tfck" init "$path" ${keep:+--keep-providers} < /dev/null; then
    echo "::error title=tfck init::Cannot install the modules and providers of $path"
    status=1
  fi
  echo '::endgroup::'
done <<< "$roots"
complete=
if [[ "${TFCK_REQUIRE_COMPLETE:-false}" == true ]]; then complete=yes; fi
"$tfck" "${places[@]}" ${complete:+--require-complete} --format github --provider-validation "$TFCK_PROVIDER_VALIDATION" ${TFCK_BASE:+--base "$TFCK_BASE"} --fail-on "$TFCK_FAIL_ON" < /dev/null || status=1
exit "$status"
