#!/usr/bin/env bash
# Run from ios/ with Xcode 26+ and an installed iPhone runtime.
set -euo pipefail
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/personal-agent-ios.XXXXXXXX")
device=
cleanup() {
  if [[ -n "$device" ]]; then
    xcrun simctl shutdown "$device" >/dev/null 2>&1 || true
    xcrun simctl delete "$device"
  fi
  rm -rf -- "$stage"
}
trap cleanup EXIT
swift test --scratch-path "$stage/package"
device=$(xcrun simctl create 'Personal Agent CI' com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro)
args=(-project PersonalAgent.xcodeproj -scheme PersonalAgent -derivedDataPath "$stage/build")
xcodebuild "${args[@]}" -destination "platform=iOS Simulator,id=$device" \
  -parallel-testing-enabled NO test
xcodebuild "${args[@]}" -configuration Release -destination 'generic/platform=iOS' \
  CODE_SIGNING_ALLOWED=NO build
