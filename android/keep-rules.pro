
# sing-box-ut (android/keep-rules.pro, appended by scripts/android-update.sh):
# app/src/main/java/android/ holds stubs of hidden system classes. On a device
# the system's own classes are loaded in their place, so their names and
# members must stay. Without these rules R8 sees interfaces nothing in the app
# implements, and turns "as IPackageInstaller" into an unconditional
# ClassCastException: installing an update through root or Shizuku always fails.
-keep class android.content.IIntentReceiver** { *; }
-keep class android.content.IIntentSender** { *; }
-keep class android.content.pm.IPackageInstaller** { *; }
