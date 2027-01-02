#!/usr/bin/env bash
# Point the native Windows client's update check at this repository's releases
# (upstream's offers the official installer, which replaces the patched core).
# Our installers have the same name in every release, so the asset is looked up
# as SFW_windows_<arch>.exe and the download is cached under its version.
# patches/0010-update-version.patch makes a higher -ut.N count as newer.
# GitHub lists the releases of one day by tag as text, ut.9 before ut.13. The
# client takes the highest version of those it reads, so it has to read more
# than upstream's three.
# Windows' emoji font has no flags: it shows a flag as two small letters. The
# client gets Twemoji instead (windows/, made by windows-font.py), listed after
# the usual text font wherever an outbound's name is shown.
# A double click on the tray icon opens the window without showing the menu first
# (windows/overlay/SFW/Tray/TrayIcon.UT.cs, called from upstream's TrayIcon.cs).
# Fails when upstream's file no longer has the lines edited here.
#
# usage: scripts/windows-update.sh CLIENT_DIR REPOSITORY   (work/clients/windows 10ta/sing-box-ut)
set -euo pipefail
client=$(cd "$1" && pwd); repo=$2
fonts="$(cd "$(dirname "$0")/.." && pwd)/windows"
case "$repo" in */*) ;; *) echo "windows-update: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac

python3 - "$client" "$repo" <<'PY'
import pathlib, sys
client, repo = pathlib.Path(sys.argv[1]), sys.argv[2]
def edit(name, pairs):
    path = client / name
    if not path.is_file():
        sys.exit(f"windows-update: {name} is gone; update this script")
    text = path.read_bytes().decode("utf-8")
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"windows-update: {name}: expected once, found {text.count(old)} times: {old}")
        text = text.replace(old, new)
    path.write_bytes(text.encode("utf-8"))
edit("SFW/Updates/UpdateInfo.cs", [
    ("https://api.github.com/repos/SagerNet/sing-box/releases", f"https://api.github.com/repos/{repo}/releases"),
    ('"?per_page=3"', '"?per_page=30"'),
    ('$"SFW-{version}-{Architecture}.exe"', '"SFW_windows_" + (Architecture == "x64" ? "amd64" : Architecture) + ".exe"'),
    ("Path.GetFileName(new Uri(DownloadURL).AbsolutePath)", '"SFW-" + VersionName + ".exe"'),
])
edit("SFW/Settings/SettingsPage.xaml.cs", [
    ("https://github.com/SagerNet/sing-box/releases", f"https://github.com/{repo}/releases"),
])
# The first family sets the line height, so Twemoji comes last. Windows 10 has no Segoe UI Variable.
emoji = "ms-appx:///Assets/Twemoji.ttf#Twemoji"
text_font, mono_font = 'FontFamily="{StaticResource TextEmojiFontUT}"', 'FontFamily="{StaticResource MonoEmojiFontUT}"'
def resource(key):
    return f'(Microsoft.UI.Xaml.Media.FontFamily)Microsoft.UI.Xaml.Application.Current.Resources["{key}"]'
height = '<x:Double x:Key="TitleBarExpandedHeight">32</x:Double>'
branch = """<Style x:Key="TrayMenuBranchStyle" TargetType="MenuFlyoutItem" BasedOn="{StaticResource DefaultMenuFlyoutItemStyle}">"""
edit("SFW/App.xaml", [
    (height, height + f"""
            <FontFamily x:Key="TextEmojiFontUT">Segoe UI Variable, Segoe UI, {emoji}</FontFamily>
            <FontFamily x:Key="MonoEmojiFontUT">Consolas, {emoji}</FontFamily>
            <Style TargetType="ToolTip" BasedOn="{{StaticResource DefaultToolTipStyle}}">
                <Setter Property="FontFamily" Value="{{StaticResource TextEmojiFontUT}}"/>
            </Style>"""),
    (branch, branch + """
                <Setter Property="FontFamily" Value="{StaticResource TextEmojiFontUT}"/>"""),
])
edit("SFW/Activity/GroupCard.xaml", [
    ('<TextBlock x:Name="Title"', '<TextBlock x:Name="Title" ' + text_font),
    ('<TextBlock Grid.ColumnSpan="2" Text="{x:Bind Tag, Mode=OneWay}"', '<TextBlock Grid.ColumnSpan="2" Text="{x:Bind Tag, Mode=OneWay}" ' + text_font),
])
edit("SFW/Activity/ConnectionsPage.xaml", [
    ('Text="{x:Bind OutboundLabel, Mode=OneWay}" FontFamily="Consolas"', 'Text="{x:Bind OutboundLabel, Mode=OneWay}" ' + mono_font),
])
edit("SFW/Activity/ConnectionsPage.xaml.cs", [
    ('text.FontFamily = new FontFamily("Consolas");', f'text.FontFamily = {resource("MonoEmojiFontUT")};'),
])
edit("SFW/Activity/LogsPage.xaml", [
    ('<TextBlock x:Name="LogText" FontFamily="Consolas"', '<TextBlock x:Name="LogText" ' + mono_font),
])
edit("SFW/Tools/Diagnostics.cs", [
    ("Header = tag,", f'Header = tag, FontFamily = {resource("TextEmojiFontUT")},'),
])
edit("SFW/Tray/TrayMenu.cs", [
    ("new RadioMenuFlyoutItem { Text = text, GroupName = group }", f'new RadioMenuFlyoutItem {{ Text = text, GroupName = group, FontFamily = {resource("TextEmojiFontUT")} }}'),
])
edit("SFW/Tray/TrayIcon.cs", [
    ("                case Select or KeySelect or ContextMenu:\n", """                case Select:
                    tray.PostClickUT();
                    break;
                case KeySelect or ContextMenu:
                    tray.CancelClickUT();
"""),
    ("                case DoubleClick:\n", """                case DoubleClick:
                    tray.NoteDoubleClickUT();
"""),
    ("        _open();\n", """        AllowForegroundUT();
        _open();
        BringToFrontUT();
"""),
])
PY
cp -R "$fonts/overlay/." "$client/"
# SFW.csproj ships everything in Assets.
grep -qF 'Include="Assets\**"' "$client/SFW/SFW.csproj" || { echo "windows-update: SFW.csproj no longer ships Assets/**; add the font another way" >&2; exit 1; }
cp "$fonts/Twemoji.ttf" "$fonts/Twemoji-LICENSE.txt" "$client/SFW/Assets/"
echo "windows-update: emoji font: Twemoji"
echo "windows-update: update check → https://github.com/$repo/releases"
