// The "/" skill palette's ranking (views/chat/SlashSkillPalette.tsx): only the palette reads it, so it loads with it.
import { hasSlashSkillQuery, rankCommands } from "./composer-commands";

/** Rank matching skills for a non-empty "/" keyword query; bare "/" returns no skills. */
export function rankSlashSkills<S extends { name: string; description?: string }>(skills: readonly S[], query: string): S[] {
  if (!hasSlashSkillQuery(query) || !skills.length) return [];
  return rankCommands(
    skills.map((skill) => ({ word: skill.name, desc: skill.description ?? "", skill })),
    query,
    skills.length,
  ).map((entry) => entry.skill);
}
