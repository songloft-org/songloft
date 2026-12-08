import DefaultTheme from 'vitepress/theme'
import { dataSymbol, useData } from 'vitepress'
import { computed, defineComponent, h, provide } from 'vue'
import Landing from './components/Landing.vue'
import CopyForLLM from './components/CopyForLLM.vue'
import './custom.css'

export default {
  extends: DefaultTheme,
  Layout: defineComponent({
    setup() {
      const data = useData()
      const localeHomeFallback = computed(() => data.frontmatter.value.localeHomeFallback === true)
      provide(dataSymbol, {
        ...data,
        theme: computed(() => localeHomeFallback.value
          ? { ...data.theme.value, i18nRouting: false }
          : data.theme.value),
        // The language menu appends the current fragment even on homepage links.
        hash: computed(() => localeHomeFallback.value ? '' : data.hash.value),
      })

      return () => h(DefaultTheme.Layout, null, {
        'doc-before': () => h(CopyForLLM),
      })
    },
  }),
  enhanceApp({ app }) {
    // 落地页顶层组件（index.md / en/index.md 中以 <Landing /> 使用）
    app.component('Landing', Landing)
  },
}
