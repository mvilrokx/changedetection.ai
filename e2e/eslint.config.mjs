// ESLint for the e2e tests (make lint-ts): typescript-eslint's strict type-checked rules, plus Playwright's.
import { defineConfig, globalIgnores } from 'eslint/config';
import playwright from 'eslint-plugin-playwright';
import tseslint from 'typescript-eslint';

export default defineConfig(
  // This file isn't part of tsconfig.json's project, so the type-checked rules can't run on it.
  globalIgnores(['eslint.config.mjs', 'test-results/']),
  tseslint.configs.strictTypeChecked,
  {
    languageOptions: {
      parserOptions: {
        projectService: true,
        tsconfigRootDir: import.meta.dirname,
      },
    },
  },
  {
    files: ['**/*.spec.ts'],
    extends: [playwright.configs['flat/recommended']],
  },
);
