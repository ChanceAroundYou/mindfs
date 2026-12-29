import { useBranchLoader } from "../../hooks/useBranchLoader";
import { useEffect, useState } from "react";
import { type GitBranchesPayload } from "../../services/git";
import { useI18n } from "../../i18n";
import { type SessionInfo } from "./actionTypes";

/** 新会话 worktree 选项：开关 + 分支模式/分支，分支列表按需拉取。 */
export function useWorktreeState({
  currentRootId,
  currentRootIsGitRepo,
  currentRootNodeId,
  currentSession,
  mode,
}: {
  currentRootId?: string | null;
  currentRootIsGitRepo: boolean;
  currentRootNodeId?: string | null;
  currentSession?: SessionInfo | null;
  mode: string;
}) {
  const { t } = useI18n();
  const [createWorktree, setCreateWorktree] = useState(false);
  const [worktreeBranchMode, setWorktreeBranchMode] = useState<"new" | "existing">("new");
  const [worktreeBranch, setWorktreeBranch] = useState("");
  const [worktreeBranches, setWorktreeBranches] = useState<GitBranchesPayload>({ branches: [] });
  const [worktreeBranchesLoading, setWorktreeBranchesLoading] = useState(false);
  const [worktreeBranchError, setWorktreeBranchError] = useState("");

  const { load, reset } = useBranchLoader(setWorktreeBranches, setWorktreeBranchesLoading, setWorktreeBranchError, t("worktree.loadBranchFailed"));

  useEffect(() => {
    if (!currentSession) {
      return;
    }
    setCreateWorktree(false);
    setWorktreeBranchMode("new");
    setWorktreeBranch("");
  }, [currentSession?.key, currentSession?.session_key, currentSession?.pending]);

  useEffect(() => {
    setCreateWorktree(false);
    setWorktreeBranchMode("new");
    setWorktreeBranch("");
    setWorktreeBranches({ branches: [] });
    setWorktreeBranchError("");
  }, [currentRootId]);

  useEffect(() => {
    if (!createWorktree || currentSession || mode === "command" || !currentRootId || !currentRootIsGitRepo) {
      reset();
      return;
    }
    void load(currentRootId, currentRootNodeId || undefined);
    return reset;
  }, [createWorktree, currentRootId, currentRootNodeId, currentRootIsGitRepo, currentSession, mode, load, reset]);

  return {
    createWorktree,
    setCreateWorktree,
    worktreeBranchMode,
    setWorktreeBranchMode,
    worktreeBranch,
    setWorktreeBranch,
    worktreeBranches,
    worktreeBranchesLoading,
    worktreeBranchError,
  };
}
