// The system's reduced motion ("Reply animation", which also asks it, is in reply-motion.ts).
export const REDUCE = "(prefers-reduced-motion: reduce)";

export const prefersReducedMotion = () => typeof matchMedia === "function" && matchMedia(REDUCE).matches;

/** How a scripted scroll moves: animated, or straight there under reduced motion (the CSS rule cannot reach scrollTo). */
export const scrollBehavior = (): ScrollBehavior => (prefersReducedMotion() ? "auto" : "smooth");
