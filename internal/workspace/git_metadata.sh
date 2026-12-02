set -euo pipefail
export LC_ALL=C

physical_dir() (
  unset CDPATH
  cd -P -- "$1"
  pwd -P
)

absolute_path() {
  case "$2" in
    /*) printf '%s\n' "$2" ;;
    *) printf '%s/%s\n' "$1" "$2" ;;
  esac
}

read_path_file() {
  test -f "$1" && test ! -L "$1" || return 1
  test "$(wc -c < "$1")" -le 4096 || return 1
  # A successful read would indicate a NUL, which is invalid in a path.
  if IFS= read -r -d '' contents < "$1"; then return 1; fi
  value=${contents%$'\n'}
  value=${value%$'\r'}
  test -n "$value" && [[ $value != *[$'\r\n']* ]]
}

linked_metadata() {
  read_path_file "$1/.git"
  [[ $value == 'gitdir: '?* ]]
  marker=$(printf '%s' "$contents" | base64 | tr -d '\r\n')
  admin=$(physical_dir "$(absolute_path "$1" "${value#gitdir: }")")
  common=$(physical_dir "$admin/../..")
  test "${admin%/*}" = "$common/worktrees"
  read_path_file "$admin/commondir"
  test "$(physical_dir "$(absolute_path "$admin" "$value")")" = "$common"
  read_path_file "$admin/gitdir"
  backlink=$(absolute_path "$admin" "$value")
  test "$(physical_dir "${backlink%/*}")/${backlink##*/}" = "$1/.git"
}

root=$(physical_dir "$1")
directory=$(physical_dir "$2")
test ! -L "$root/.git"
if [ -d "$root/.git" ]; then
  common="$root/.git"
  admin="$common"
  marker=-
else
  linked_metadata "$root"
fi
if [ "$directory" != "$root" ]; then
  workspace_common=$common
  linked_metadata "$directory"
  test "$common" = "$workspace_common"
fi
if [ "$marker" != - ]; then
  [[ $common != "$directory" && $common != "$directory/"* ]]
fi
printf '%s\n' "$directory" "$admin" "$common" "$marker"
