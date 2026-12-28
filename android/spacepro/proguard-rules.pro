# Keep PICO Spatial SDK entry points and Kotlinx Serialization wire contracts in release builds.
-dontobfuscate
-keepattributes SourceFile,LineNumberTable,InnerClasses,EnclosingMethod,Signature,RuntimeVisibleAnnotations

-keep class persona.spacepro.platform.** { *; }
-keep class com.pico.spatial.** { *; }
-keep class persona.core.contracts.** { *; }
-keep class persona.core.hub.** { *; }
-keep class persona.core.demo.** { *; }
-keep class * extends java.lang.Throwable { *; }

# WebView JavaScript bridges are invoked through reflection by android.webkit. Keep annotated methods and
# the concrete bridge classes, including nested classes referenced by addJavascriptInterface.
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class persona.spacepro.ui.SpaceProJsBridge { *; }
-keep class persona.spacepro.ui.SpaceProJsBridge$* { *; }
-keep class persona.spacepro.ui.ScreenPageBridge { *; }
-keep class persona.spacepro.ui.ScreenPageBridge$* { *; }

# The SSH tunnel (docs/android/pico-space-pro.md "Connecting through an SSH tunnel"), the same rules as :app: JSch makes
# its key exchanges, ciphers, MACs, hashes, signatures and sign-in methods from class names in its config, and
# SshAlgorithms names Tink's X25519 and Ed25519 there.
-keep class com.jcraft.jsch.jce.** { <init>(); }
-keep class com.jcraft.jsch.CipherNone, com.jcraft.jsch.DH*, com.jcraft.jsch.UserAuthNone, com.jcraft.jsch.UserAuthPublicKey { <init>(); }
-keep class persona.core.hub.tunnel.TinkX25519, persona.core.hub.tunnel.TinkEd25519 { <init>(); }
