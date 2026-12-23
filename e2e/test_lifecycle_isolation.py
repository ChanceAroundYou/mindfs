"""Exercise the isolated server launcher without starting a real process."""
from pathlib import Path
from unittest.mock import patch

import pytest


def test_lifecycle_backend_is_not_parent_session(tmp_path, monkeypatch):
    import conftest

    inherited = ('MINDFS_CALLER_TOKEN', 'MINDFS_ADDR', 'ANTHROPIC_API_KEY',
                 'OPENAI_API_KEY', 'SSH_AUTH_SOCK', 'CLAUDE_CONFIG_DIR')
    for key in inherited:
        monkeypatch.setenv(key, 'parent-only')
    monkeypatch.setenv('XDG_DATA_HOME', '/parent/data')
    with patch.object(conftest.subprocess, 'run'), patch.object(
        conftest.subprocess, 'Popen', side_effect=RuntimeError('captured')
    ) as spawn:
        with pytest.raises(RuntimeError, match='captured'):
            next(conftest.backend.__wrapped__(tmp_path, tmp_path / 'dist', 43210))
    env = spawn.call_args.kwargs['env']
    assert set(inherited).isdisjoint(env)
    assert env['XDG_CONFIG_HOME'] == str(tmp_path)
    assert Path(env['HOME']).is_relative_to(tmp_path)
    assert Path(env['XDG_DATA_HOME']).is_relative_to(tmp_path)
    assert spawn.call_args.args[0][-1] == '127.0.0.1:43210'
