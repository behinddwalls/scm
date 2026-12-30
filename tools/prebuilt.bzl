"""Programs that builds and tests run, downloaded for each platform.

Each program becomes one repository for each platform, such as
@postgres_linux_amd64. //tools:BUILD.bazel picks the one for the machine.
"""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive", "http_file")

PLATFORMS = ["darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64"]

_ACTIONLINT = "https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_"
_BUF = "https://github.com/bufbuild/buf/releases/download/v1.76.0/buf-"
_COMPOSE = "https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-"
_GIT = "https://github.com/desktop/dugite-native/releases/download/v2.56.1-1/dugite-native-v2.56.1-43cd244-"
# example/scm-server/compose.yaml has the versions of these two as well. Change them together.
_POSTGRES = "https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/"
_SEAWEEDFS = "https://github.com/seaweedfs/seaweedfs/releases/download/4.59/"
_ZIZMOR = "https://github.com/zizmorcore/zizmor/releases/download/v1.33.1/zizmor-"

# The files of each archive that are used. An archive's top folder, if it has
# one, is left out of the paths.
_FILES = {
    "actionlint": ["actionlint"],
    "git": ["bin/git", "libexec/git-core/**", "share/git-core/templates/**"],
    "postgres": ["bin/initdb", "bin/postgres", "lib/*.so*", "lib/*.dylib", "share/**"],
    "seaweedfs": ["weed"],
    "zizmor": ["zizmor"],
}

# For each platform: the rest of the URL, and the SHA-256 of the file.
_DOWNLOADS = {
    "actionlint": (_ACTIONLINT, {
        "darwin_amd64": ("darwin_amd64.tar.gz", "5b44c3bc2255115c9b69e30efc0fecdf498fdb63c5d58e17084fd5f16324c644"),
        "darwin_arm64": ("darwin_arm64.tar.gz", "aba9ced2dee8d27fecca3dc7feb1a7f9a52caefa1eb46f3271ea66b6e0e6953f"),
        "linux_amd64": ("linux_amd64.tar.gz", "8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8"),
        "linux_arm64": ("linux_arm64.tar.gz", "325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6"),
    }),
    "buf": (_BUF, {
        "darwin_amd64": ("Darwin-x86_64", "53ebb24b13a1d9073c1b0880d4becf506409188d5a7292c1b093c5fc51e2c4a6"),
        "darwin_arm64": ("Darwin-arm64", "e911a56bc976944429e4435e754a7bcd2431354e797be622eeed891611f2664c"),
        "linux_amd64": ("Linux-x86_64", "a5207dc47826c273d84ce310b803e802c44d5de7d00e999ab3f240905696a0b8"),
        "linux_arm64": ("Linux-aarch64", "fdb1d5ab6aedbc5b87974e6266ac45c34335fc68675682809871185d0df8ed49"),
    }),
    "compose": (_COMPOSE, {
        "darwin_amd64": ("darwin-x86_64", "59ddcb7f6a077b2b11b361fca4c62a1de20fd44054ec6c98188c9bb993db4fbb"),
        "darwin_arm64": ("darwin-aarch64", "775ddf9cfad37b21a29dd83707481d3806c2a83ed2139bc5f19543857d341d81"),
        "linux_amd64": ("linux-x86_64", "cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359"),
        "linux_arm64": ("linux-aarch64", "e169103deb35aa6633a78eca0a2a0658275d573dd689a33c839c71badfa00cce"),
    }),
    "git": (_GIT, {
        "darwin_amd64": ("macOS-x64.tar.gz", "4522e2bdcc52c8f205f5fe561d337a24fa0a16d190ac47eb85fcc09a5fdb9da4"),
        "darwin_arm64": ("macOS-arm64.tar.gz", "50d3cc0c2370304a137f52083912607b458fd05b2e1fed323379a8d264b5582a"),
        "linux_amd64": ("ubuntu-x64.tar.gz", "ec5d29407d0cf0a0cbd00bbd89b79a91a8213c03581893fcc5e3709387c9ca19"),
        "linux_arm64": ("ubuntu-arm64.tar.gz", "6b6ee4dd181bc513d4a5b63be9ddfd11c629c870a6bcd4fa5485ab9348f6e8be"),
    }),
    "postgres": (_POSTGRES, {
        "darwin_amd64": ("postgresql-18.7.0-x86_64-apple-darwin.tar.gz", "9cd649259d6bf4af60a235e772c83853df215b63f4c1967c2eed7f9376aefb89"),
        "darwin_arm64": ("postgresql-18.7.0-aarch64-apple-darwin.tar.gz", "86456c0ed99d2466524eaa074db6580cf7d748b91042e252c83eaca9a9d216e7"),
        "linux_amd64": ("postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz", "53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4"),
        "linux_arm64": ("postgresql-18.7.0-aarch64-unknown-linux-gnu.tar.gz", "6fcf45163aa044fe58597885b0e27c4b1614c53ad088d4d0ebbbfdf5df510eaf"),
    }),
    "seaweedfs": (_SEAWEEDFS, {
        "darwin_amd64": ("darwin_amd64.tar.gz", "3cfc0e8a0bf0e7e3062cc178827a6ce99d1395780457c3679cd18d447030597a"),
        "darwin_arm64": ("darwin_arm64.tar.gz", "a4264d3e8aacc785be75a8e1b6407724c0d9d64dd398f0ba9d02846be3cdde67"),
        "linux_amd64": ("linux_amd64.tar.gz", "6d4d63ecde9772b34aea4a23d159179dab050ad5d0163d2718d619c88728d8ab"),
        "linux_arm64": ("linux_arm64.tar.gz", "671fec214cf7ffcd92be414524790d726f77676e874d12f7d0f58d504456bf08"),
    }),
    "zizmor": (_ZIZMOR, {
        "darwin_amd64": ("x86_64-apple-darwin.tar.gz", "8b609d38243c6dd6ddd29bf93d02d886eb507383fe4735b1cde73e66e4de4f29"),
        "darwin_arm64": ("aarch64-apple-darwin.tar.gz", "68516d45723aac36e9c87c47d56e8418009fcb919c6ceb44514d85b9d0c1c011"),
        "linux_amd64": ("x86_64-unknown-linux-gnu.tar.gz", "3e6a301c7a820a2501915f5a9de8c0486da82bdec7965f068477538a98743d43"),
        "linux_arm64": ("aarch64-unknown-linux-gnu.tar.gz", "aa487c792a7cbbe86e4f8dccd3b66de33b3b51813c090aaa0842d7ea08a3fc35"),
    }),
}

_BUILD_FILE = """
package(default_visibility = ["//visibility:public"])

exports_files(glob(["bin/*", "actionlint", "weed", "zizmor"], allow_empty = True))

filegroup(name = "files", srcs = glob({files}, exclude = ["share/doc/**"], allow_empty = True))
"""

def _prebuilt_impl(ctx):
    for name, (url, platforms) in _DOWNLOADS.items():
        for platform, (path, sha256) in platforms.items():
            repo = name + "_" + platform
            if path.endswith(".tar.gz"):
                http_archive(
                    name = repo,
                    build_file_content = _BUILD_FILE.format(files = repr(_FILES[name])),
                    sha256 = sha256,
                    strip_prefix = path.removesuffix(".tar.gz") if name == "postgres" else "",
                    url = url + path,
                )
            else:
                http_file(
                    name = repo,
                    downloaded_file_path = name,
                    executable = True,
                    sha256 = sha256,
                    url = url + path,
                )
    return ctx.extension_metadata(
        reproducible = True,
        root_module_direct_deps = [n + "_" + p for n in _DOWNLOADS for p in PLATFORMS],
        root_module_direct_dev_deps = [],
    )

prebuilt = module_extension(implementation = _prebuilt_impl)

def for_this_platform(name, repo, target):
    """Declares an alias for a target in the repository for the machine."""
    native.alias(
        name = name,
        actual = select({
            ":" + platform: "@{}_{}//{}".format(repo, platform, target)
            for platform in PLATFORMS
        }),
        visibility = ["//:__subpackages__"],
    )
