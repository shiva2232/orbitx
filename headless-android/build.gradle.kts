rootProject.layout.buildDirectory.set(file("../build/orbitx-headless"))

subprojects {
    layout.buildDirectory.set(rootProject.layout.buildDirectory.dir(name))
}
