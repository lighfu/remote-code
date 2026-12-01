import java.util.Properties
import javax.xml.parsers.DocumentBuilderFactory
import org.w3c.dom.Element

plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
}

val releaseSigningProperties = Properties().apply {
    val source = rootProject.file("signing.properties")
    if (source.isFile) source.inputStream().use { load(it) }
}
fun releaseSigningValue(environmentName: String, propertyName: String): String? =
    providers.environmentVariable(environmentName).orNull?.takeIf { it.isNotBlank() }
        ?: releaseSigningProperties.getProperty(propertyName)?.takeIf { it.isNotBlank() }

val releaseStoreFile = releaseSigningValue("ANDROID_RELEASE_KEYSTORE_FILE", "storeFile")?.let { rootProject.file(it) }
val releaseStorePassword = releaseSigningValue("ANDROID_RELEASE_STORE_PASSWORD", "storePassword")
val releaseKeyAlias = releaseSigningValue("ANDROID_RELEASE_KEY_ALIAS", "keyAlias")
val releaseKeyPassword = releaseSigningValue("ANDROID_RELEASE_KEY_PASSWORD", "keyPassword")

android {
    namespace = "dev.remotecode"
    compileSdk {
        version = release(37) { minorApiLevel = 2 }
    }

    defaultConfig {
        applicationId = "net.ajisaiflow.remotecode"
        minSdk = 29
        targetSdk = 36
        // 更新時はバージョン番号とビルド番号を両方上げる。
        versionCode = 169
        versionName = "0.18.110"
    }

    signingConfigs {
        create("release") {
            storeFile = releaseStoreFile
            storePassword = releaseStorePassword
            keyAlias = releaseKeyAlias
            keyPassword = releaseKeyPassword
            storeType = "PKCS12"
        }
    }
    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            signingConfig = signingConfigs.getByName("release")
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures {
        compose = true
    }
    testOptions {
        unitTests.isIncludeAndroidResources = true
    }
}

@CacheableTask
abstract class GenerateServerLabels : DefaultTask() {
    @get:InputFiles
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val defaultStrings: ConfigurableFileCollection

    @get:InputFile
    @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val englishStrings: RegularFileProperty

    @get:OutputDirectory
    abstract val outputDirectory: DirectoryProperty

    @TaskAction
    fun generate() {
        val factory = DocumentBuilderFactory.newInstance()
        factory.isNamespaceAware = true
        factory.setFeature("http://apache.org/xml/features/disallow-doctype-decl", true)
        val parser = factory.newDocumentBuilder()
        fun labels(file: File): List<Element> {
            val strings = parser.parse(file).getElementsByTagName("string")
            return List(strings.length) { strings.item(it) as Element }
        }
        val english = labels(englishStrings.get().asFile).associateBy { it.getAttribute("name") }
        val paths = linkedMapOf<String, String>()
        val messages = linkedMapOf<String, String>()
        val aliases = linkedMapOf<String, String>()
        val legacyAliases = linkedMapOf<String, String>()
        val catalogName = Regex("control_path_catalog_[0-9]+")
        val toolsNamespace = "http://schemas.android.com/tools"
        for (file in defaultStrings.files.sortedBy(File::getName)) {
            for (element in labels(file)) {
                val name = element.getAttribute("name")
                val value = element.textContent.removeSurrounding("\"")
                // Opted-in translations also serve as exact lookup keys for legacy server messages.
                val use = element.getAttributeNS(toolsNamespace, "serverMessage")
                check(use.isEmpty() || use == "label" || use == "alias" || use == "both") { "Invalid serverMessage for $name: $use" }
                if (catalogName.matches(name)) paths.addLabel(value, "R.string.$name")
                if (use == "label" || use == "both") messages.addLabel(value, "R.string.$name")
                if (use == "alias" || use == "both") {
                    val key = english.getValue(name).textContent.removeSurrounding("\"")
                    aliases.addLabel(key, javaString(value))
                }
                // Older servers can send different English text than the current UI translation.
                val legacyEnglish = element.getAttributeNS(toolsNamespace, "serverEnglishAlias")
                if (legacyEnglish.isNotEmpty()) legacyAliases.addLabel(legacyEnglish, javaString(value))
            }
        }
        val source = buildString {
            appendLine("package dev.remotecode.i18n;")
            appendLine("import dev.remotecode.R;")
            appendLine("import java.util.LinkedHashMap;")
            appendLine("import java.util.Map;")
            appendLine("final class GeneratedServerLabels {")
            fun writeMap(name: String, type: String, entries: Map<String, String>) {
                appendLine("    static Map<String, $type> $name() {")
                appendLine("        var entries = new LinkedHashMap<String, $type>();")
                for ((key, value) in entries) appendLine("        entries.put(${javaString(key)}, $value);")
                appendLine("        return entries;")
                appendLine("    }")
            }
            writeMap("controlPaths", "Integer", paths)
            writeMap("messages", "Integer", messages)
            writeMap("englishAliases", "String", aliases + legacyAliases)
            appendLine("}")
        }
        val output = outputDirectory.file("dev/remotecode/i18n/GeneratedServerLabels.java").get().asFile
        output.parentFile.mkdirs()
        output.writeText(source)
    }

    private fun MutableMap<String, String>.addLabel(key: String, value: String) {
        check(putIfAbsent(key, value) == null) { "Duplicate server label: $key" }
    }

    private fun javaString(value: String): String = "\"" + value.replace("\\", "\\\\").replace("\"", "\\\"")
        .replace("\r", "\\r").replace("\n", "\\n").replace("\t", "\\t") + "\""
}

androidComponents {
    onVariants { variant ->
        val buildType = variant.name
        val generate = tasks.register<GenerateServerLabels>(
            "generate${buildType.replaceFirstChar(Char::uppercaseChar)}ServerLabels",
        ) {
            defaultStrings.from(fileTree("src/main/res/values") { include("strings*.xml") })
            englishStrings.set(layout.projectDirectory.file("src/main/res/values-en/strings.xml"))
            outputDirectory.set(layout.buildDirectory.dir("generated/serverLabels/$buildType"))
        }
        variant.sources.java?.addGeneratedSourceDirectory(generate, GenerateServerLabels::outputDirectory)
    }
    onVariants(selector().withBuildType("release")) { variant ->
        // Keep the locales declared in res/xml/locales_config.xml.
        variant.androidResources.localeFilters.addAll("ja", "en", "zh-rCN", "b+zh+Hant", "ko")
    }
}

val validateReleaseSigning = tasks.register("validateReleaseSigning") {
    group = "verification"
    val missing = listOfNotNull(
        "storeFile".takeIf { releaseStoreFile == null },
        "storePassword".takeIf { releaseStorePassword == null },
        "keyAlias".takeIf { releaseKeyAlias == null },
        "keyPassword".takeIf { releaseKeyPassword == null },
    )
    val keystoreFile = releaseStoreFile
    doLast {
        check(missing.isEmpty()) {
            "Release signing is required. Set ${missing.joinToString()} in android/signing.properties or the ANDROID_RELEASE_* environment variables."
        }
        check(keystoreFile?.isFile == true) { "Release keystore was not found. Check storeFile or ANDROID_RELEASE_KEYSTORE_FILE." }
    }
}
tasks.matching { it.name == "preReleaseBuild" || it.name == "validateSigningRelease" }.configureEach {
    dependsOn(validateReleaseSigning)
}

kotlin {
    jvmToolchain(21)
    compilerOptions {
        jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
        optIn.addAll(
            "androidx.compose.material3.ExperimentalMaterial3Api",
            "androidx.compose.material3.ExperimentalMaterial3ExpressiveApi",
        )
    }
}

dependencies {
    testImplementation("junit:junit:4.13.2")
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.lifecycle.process)
    implementation(libs.androidx.navigation.compose)
    implementation(libs.androidx.datastore.preferences)
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.compose.ui.google.fonts)
    implementation(libs.compose.ui.tooling.preview)
    implementation(libs.compose.material3)
    implementation(libs.compose.icons.extended)
    implementation(libs.okhttp)
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.kotlinx.coroutines.android)
    implementation(libs.markdown.m3)
    implementation(libs.latex.renderer)
    debugImplementation(libs.compose.ui.tooling)
}
