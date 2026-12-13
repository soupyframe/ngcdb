# SPDX-License-Identifier: AGPL-3.0-only
#
# Makes this checkout importable as the ngcdb.cmdb collection, so tests load
# the plugin through Ansible's real plugin loader (option parsing, docs,
# cache plugins) without installing anything.

import os
import pathlib
import tempfile

import pytest

COLLECTION_ROOT = pathlib.Path(__file__).resolve().parents[2]

_collections = tempfile.mkdtemp(prefix="ngcdb-collections-")
_ns = pathlib.Path(_collections, "ansible_collections", "ngcdb")
_ns.mkdir(parents=True)
os.symlink(COLLECTION_ROOT, _ns / "cmdb", target_is_directory=True)

from ansible.plugins.loader import init_plugin_loader  # noqa: E402

init_plugin_loader([_collections])


@pytest.fixture
def collection_root():
    return COLLECTION_ROOT
