#!/usr/bin/env bash
set -euo pipefail

fail() { echo "::error::$*" >&2; exit 1; }
[[ $GITHUB_REF == refs/heads/main ]] || fail "请选择 main 分支"
number='(0|[1-9][0-9]*)'
stable="^v$number\\.$number\\.$number"
[[ $VERSION =~ ${stable}(-rc\.${number})?$ && ${#VERSION} -le 128 ]] || fail "版本格式应为 vX.Y.Z 或 vX.Y.Z-rc.N"
rc=false
if [[ $VERSION == *-rc.* ]]; then rc=true; fi
if [[ $1 == validate ]]; then exit 0; fi

tag="$IMAGE:$VERSION"
if [[ $1 == check ]]; then
  # 重跑时只允许复用相同提交的标签和镜像，防止覆盖已发布的其他构建。
  commit=$(git rev-list -n1 "refs/tags/$VERSION" 2>/dev/null || true)
  [[ -z $commit || $commit == "$GITHUB_SHA" ]] || fail "Git 标签已指向其他提交"
  releases=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" --jq '.[] | [.tag_name,.draft,.prerelease] | @tsv')
  state=new
  while IFS=$'\t' read -r name draft prerelease; do
    if [[ $name == "$VERSION" ]]; then
      [[ $commit == "$GITHUB_SHA" && $prerelease == "$rc" ]] || fail "已有 Release 与目标版本不匹配"
      state=published
      if [[ $draft == true ]]; then state=draft; fi
    elif [[ $rc == false && $draft == false && $prerelease == false && $name =~ ${stable}$ ]]; then
      printf '%s\n' "$name" "$VERSION" | sort -V -C || fail "正式版必须高于 $name"
    fi
  done <<< "$releases"
  echo "state=$state" >> "$GITHUB_OUTPUT"
  if result=$(docker pull "$tag" 2>&1); then
    revision=$(docker inspect -f '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$tag")
    [[ $revision == "$GITHUB_SHA" ]] || fail "已有镜像来自其他提交"
    echo "reuse=true" >> "$GITHUB_OUTPUT"
  elif ! grep -Eqi 'manifest unknown|not found|name unknown' <<< "$result"; then
    fail "$result"
  fi
  exit 0
fi

[[ $1 == publish ]] || fail "未知发布步骤"
if [[ $REUSE != true ]]; then docker push "$tag"; fi
if [[ $STATE != published ]]; then
  archive="tg-x-$VERSION-linux-amd64.tar.gz"
  docker save "$tag" | gzip > "$archive"
  sha256sum "$archive" compose.yaml .env.example > SHA256SUMS
  if ! git show-ref --verify --quiet "refs/tags/$VERSION"; then
    git tag "$VERSION" "$GITHUB_SHA"
    git push origin "refs/tags/$VERSION"
  fi
  if [[ $STATE == new ]]; then
    gh release create "$VERSION" --verify-tag --draft --prerelease="$rc" --generate-notes --title "$VERSION"
  fi
  gh release upload "$VERSION" "$archive" compose.yaml .env.example SHA256SUMS --clobber
  # RC 同样公开发布并提供完整附件，只让正式版更新两个 latest 指针。
  latest=true
  if [[ $rc == true ]]; then latest=false; fi
  gh release edit "$VERSION" --draft=false --prerelease="$rc" --latest="$latest"
fi
if [[ $rc == false ]]; then
  docker tag "$tag" "$IMAGE:latest"
  docker push "$IMAGE:latest"
fi
