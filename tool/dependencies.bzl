"""Tests for the rules in AGENTS.md about what may depend on what."""

load("@bazel_skylib//rules:diff_test.bzl", "diff_test")
load("@bazel_skylib//rules:write_file.bzl", "write_file")
load("@rules_go//go:def.bzl", "GoArchive")

def never_depends_on(name, target, packages):
    """Fails if a target needs certain packages, directly or through others.

    Args:
      name: the name of the test.
      target: the target that is checked. Its tests aren't.
      packages: a regular expression for the packages that it may not need,
        without the slashes in front.
    """
    native.genquery(
        name = name + "_found",
        expression = """
            filter("^//({packages}):", kind("go_library rule", deps({target})))
            except {target}
        """.format(packages = packages, target = target),
        scope = [target],
        testonly = True,
    )
    write_file(
        name = name + "_allowed",
        out = name + "_allowed.txt",
        testonly = True,
    )
    diff_test(
        name = name,
        size = "small",
        failure_message = "{} may not depend on the packages above. The rule is in AGENTS.md.".format(target),
        file1 = name + "_allowed",
        file2 = name + "_found",
    )

def _own_sources_impl(ctx):
    archives = depset(transitive = [dep[GoArchive].transitive for dep in ctx.attr.deps])
    return DefaultInfo(files = depset([
        src
        for archive in archives.to_list()
        if not archive.label.repo_name
        for src in archive.srcs
    ]))

own_sources = rule(
    implementation = _own_sources_impl,
    doc = "The source files of Go packages, and of those packages of this repository that they need.",
    attrs = {"deps": attr.label_list(providers = [GoArchive])},
)
