import path from 'node:path'
import { fileURLToPath } from 'node:url'
import js from '@eslint/js'
import ts from 'typescript-eslint'
import hooks from 'eslint-plugin-react-hooks'
import query from '@tanstack/eslint-plugin-query'
import router from '@tanstack/eslint-plugin-router'

const root = path.dirname(fileURLToPath(import.meta.url))
const adapter = path.join(root, 'src/infrastructure/BrowserLifecycle.tsx')
const effects = new Set(['useEffect', 'useLayoutEffect', 'useInsertionEffect'])
function name(node) {
  return node?.name ?? node?.value
}
const architecture = {
  meta: { type: 'problem', schema: [], messages: { boundary: '{{reason}}' } },
  create(context) {
    const file = context.filename
    const report = (node, reason) =>
      context.report({ node, messageId: 'boundary', data: { reason } })
    const isTest = /\.test\.tsx?$/.test(file)
    const feature = file.includes('/src/features/')
    const ui = file.includes('/src/ui/')
    const infra = file.includes('/src/infrastructure/')
    const reactNames = new Set()
    function checkImport(node) {
      const source = node.source?.value
      if (typeof source !== 'string') return
      const resolved = source.startsWith('.')
        ? path.resolve(path.dirname(file), source).replace(/\.(tsx?|jsx?)$/, '')
        : source
      const exported = node.type !== 'ImportDeclaration'
      const specifiers = node.specifiers ?? []
      const sourceName = (specifier) =>
        name(exported ? specifier.local : specifier.imported)
      if (source === 'react') {
        if (
          exported &&
          node.type === 'ExportAllDeclaration' &&
          file !== adapter
        )
          report(
            node,
            'Effects belong in a named infrastructure integration adapter.',
          )
        for (const specifier of specifiers) {
          if (file !== adapter && effects.has(sourceName(specifier)))
            report(
              specifier,
              'Effects belong in a named infrastructure integration adapter.',
            )
          if (
            exported &&
            file !== adapter &&
            sourceName(specifier) === 'default'
          )
            report(
              specifier,
              'Effects belong in a named infrastructure integration adapter.',
            )
          if (
            (!exported && specifier.type !== 'ImportSpecifier') ||
            (!exported && name(specifier.imported) === 'default')
          )
            reactNames.add(specifier.local.name)
        }
      }
      if (isTest) return
      if (
        feature &&
        resolved === path.join(root, 'src/infrastructure/session') &&
        (node.type === 'ExportAllDeclaration' ||
          node.specifiers?.some(
            (specifier) =>
              ![
                'AccountSession',
                'Credentials',
                'HistoryFilters',
                'HistorySnapshot',
              ].includes(sourceName(specifier)),
          ))
      )
        report(
          node,
          'Features consume the narrow AccountSession interface only.',
        )
      if (
        feature &&
        !source.startsWith('.') &&
        !['react', 'zod', '@tanstack/react-query'].includes(source)
      )
        report(
          node,
          'Features use approved dependencies and the public infrastructure interfaces.',
        )
      if (
        feature &&
        source === '@tanstack/react-query' &&
        (node.type === 'ExportAllDeclaration' ||
          specifiers.some(
            (specifier) =>
              !['ImportSpecifier', 'ExportSpecifier'].includes(
                specifier.type,
              ) ||
              ![
                'useQuery',
                'useSuspenseQuery',
                'useIsFetching',
                'useInfiniteQuery',
              ].includes(sourceName(specifier)),
          ))
      )
        report(
          node,
          'Features observe Account queries; Session owns query construction and caches.',
        )
      if (
        ui &&
        !source.startsWith('.') &&
        !['react', 'react-aria-components'].includes(source)
      )
        report(
          node,
          'UI primitives use React, native controls and React Aria only.',
        )
      if (
        ui &&
        source.startsWith('.') &&
        !resolved.startsWith(path.join(root, 'src/ui/'))
      )
        report(node, 'UI primitives import only other UI primitives.')
      if (infra && /\/src\/(app|features|ui)\//.test(resolved))
        report(
          node,
          'Infrastructure cannot import application or feature code.',
        )
      if (feature && resolved.includes('/src/app/'))
        report(
          node,
          'Features receive dependencies through their public interfaces.',
        )
      if (
        feature &&
        resolved.includes('/src/infrastructure/') &&
        !['session', 'api', 'navigation'].some(
          (entry) => resolved === path.join(root, 'src/infrastructure', entry),
        )
      )
        report(
          node,
          'Features use the session, API error and navigation interfaces only.',
        )
      if (feature && resolved.includes('/src/features/')) {
        const own = file.split('/src/features/')[1].split('/')[0]
        const target = resolved.split('/src/features/')[1].split('/')[0]
        if (own !== target)
          report(node, 'Features do not import other features.')
      }
      if (
        (feature || ui) &&
        source === '@tanstack/react-query' &&
        specifiers.some((specifier) =>
          ['QueryClient', 'useMutation', 'useQueryClient'].includes(
            sourceName(specifier),
          ),
        )
      )
        report(
          node,
          'Account caches and submissions belong to the session boundary.',
        )
    }
    return {
      ImportDeclaration: checkImport,
      ExportNamedDeclaration: checkImport,
      ExportAllDeclaration: checkImport,
      ImportExpression(node) {
        if (!isTest)
          report(
            node,
            'Use static imports so architectural boundaries remain checkable.',
          )
      },
      VariableDeclarator(node) {
        if (reactNames.has(node.init?.name)) {
          if (node.id.type === 'Identifier') reactNames.add(node.id.name)
          if (
            file !== adapter &&
            node.id.type === 'ObjectPattern' &&
            node.id.properties.some((property) => property.computed)
          )
            report(
              node,
              'Computed React destructuring cannot bypass the adapter boundary.',
            )
        }
      },
      Identifier(node) {
        if (
          !isTest &&
          !file.endsWith('/infrastructure/http.ts') &&
          node.parent.type !== 'TSTypeQuery' &&
          ['fetch', 'XMLHttpRequest', 'WebSocket', 'EventSource'].includes(
            node.name,
          )
        )
          report(node, 'Network references belong to infrastructure/http.ts.')
      },
      MemberExpression(node) {
        if (
          !isTest &&
          !file.endsWith('/infrastructure/http.ts') &&
          [
            'fetch',
            'XMLHttpRequest',
            'WebSocket',
            'EventSource',
            'sendBeacon',
          ].includes(name(node.property))
        )
          report(node, 'Network references belong to infrastructure/http.ts.')
        if (
          file !== adapter &&
          (effects.has(name(node.property)) ||
            (node.computed && reactNames.has(node.object.name)))
        )
          report(
            node,
            'Effect access is restricted to the named integration adapter.',
          )
      },
      Property(node) {
        if (file !== adapter && effects.has(name(node.key)))
          report(node, 'Effect aliases cannot bypass the adapter boundary.')
      },
      CallExpression(node) {
        if (
          !isTest &&
          !file.endsWith('/infrastructure/http.ts') &&
          [
            'fetch',
            'XMLHttpRequest',
            'WebSocket',
            'EventSource',
            'sendBeacon',
          ].includes(name(node.callee.property) ?? name(node.callee))
        )
          report(
            node,
            'HTTP and cancellation belong to infrastructure/http.ts.',
          )
      },
      NewExpression(node) {
        if (
          !isTest &&
          ['XMLHttpRequest', 'WebSocket', 'EventSource'].includes(
            name(node.callee),
          )
        )
          report(node, 'Network access belongs to the HTTP boundary.')
      },
    }
  },
}

export default ts.config(
  {
    ignores: [
      'dist/**',
      'node_modules/**',
      'test-results/**',
      'playwright-report/**',
    ],
  },
  {
    linterOptions: {
      noInlineConfig: true,
      reportUnusedDisableDirectives: 'error',
    },
  },
  { ...js.configs.recommended, files: ['**/*.js'] },
  {
    files: ['**/*.ts', '**/*.tsx'],
    extends: [
      js.configs.recommended,
      ...ts.configs.recommendedTypeChecked,
      hooks.configs.flat.recommended,
      query.configs['flat/recommended'],
      router.configs['flat/recommended'],
    ],
    languageOptions: {
      parserOptions: { projectService: true, tsconfigRootDir: root },
    },
    rules: {
      '@typescript-eslint/no-floating-promises': [
        'error',
        { ignoreVoid: false },
      ],
      '@typescript-eslint/ban-ts-comment': [
        'error',
        {
          'ts-expect-error': true,
          'ts-ignore': true,
          'ts-nocheck': true,
          'ts-check': false,
        },
      ],
      '@typescript-eslint/consistent-type-imports': 'error',
      '@typescript-eslint/no-non-null-assertion': 'error',
      'no-console': 'error',
      'no-restricted-syntax': [
        'error',
        {
          selector:
            'TSAsExpression:not([typeAnnotation.type="TSConstKeyword"]):not([typeAnnotation.typeName.name="const"])',
          message:
            'Narrow unknown values or validate them with Zod; do not cast them.',
        },
      ],
    },
  },
  {
    files: ['src/**/*.ts', 'src/**/*.tsx'],
    plugins: { architecture: { rules: { boundaries: architecture } } },
    rules: { 'architecture/boundaries': 'error' },
  },
)
