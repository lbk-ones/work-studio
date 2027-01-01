import { HighlightStyle, syntaxHighlighting } from '@codemirror/language'
import { tags } from '@lezer/highlight'

export const sqlHighlightStyle = HighlightStyle.define([
  { tag: tags.keyword, color: '#5743c7', fontWeight: '650' },
  { tag: [tags.string, tags.regexp], color: '#107548' },
  { tag: [tags.number, tags.bool, tags.null], color: '#b55311' },
  { tag: [tags.typeName, tags.standard(tags.name), tags.propertyName], color: '#0c7394' },
  { tag: [tags.comment], color: '#778398', fontStyle: 'italic' },
  { tag: [tags.operator, tags.punctuation], color: '#536183' },
])
export const sqlHighlight = syntaxHighlighting(sqlHighlightStyle)
