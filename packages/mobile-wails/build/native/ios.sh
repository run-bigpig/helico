#!/usr/bin/env bash
set -euo pipefail

if [[ $(uname -s) != Darwin ]]; then
    echo 'Building Helico for iOS requires macOS and a full Xcode installation.' >&2
    exit 1
fi

project=build/ios/xcode/main.xcodeproj
build=(-project "$project" -scheme helico -derivedDataPath "$PWD/bin/ios"
    "CURRENT_PROJECT_VERSION=${HELICO_MOBILE_BUILD:-2}" "MARKETING_VERSION=${HELICO_MOBILE_VERSION:-1.0.0}")

case ${1:?expected simulator, run, device, or ipa} in
    simulator|run)
        xcodebuild "${build[@]}" -configuration Debug -sdk iphonesimulator -destination 'generic/platform=iOS Simulator' \
            CODE_SIGNING_ALLOWED=NO build
        if [[ $1 == run ]]; then
            xcrun simctl install booted bin/ios/Build/Products/Debug-iphonesimulator/helico.app
            xcrun simctl launch booted dev.helico.mobile
        fi
        ;;
    device|ipa)
        : "${DEVELOPMENT_TEAM:?Set the Apple signing team to build for iOS devices}"
        build+=(-configuration Release -sdk iphoneos -destination 'generic/platform=iOS' "DEVELOPMENT_TEAM=$DEVELOPMENT_TEAM")
        if [[ $1 == device ]]; then
            xcodebuild "${build[@]}" build
        else
            : "${EXPORT_OPTIONS_PLIST:?Set the path to an Xcode exportOptions plist}"
            xcodebuild "${build[@]}" -archivePath "$PWD/bin/helico.xcarchive" archive
            xcodebuild -exportArchive -archivePath "$PWD/bin/helico.xcarchive" -exportPath "$PWD/bin" \
                -exportOptionsPlist "$EXPORT_OPTIONS_PLIST"
        fi
        ;;
    *) echo "Unsupported build action: $1" >&2; exit 1 ;;
esac
