package tool

import (
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlToMarkdown turns an HTML page into markdown as markdownify does with heading_style="ATX" and bullets="-".
// The elements that hold code or embedded objects (script, style, noscript, iframe, object, embed) are dropped.
func htmlToMarkdown(page string) string {
	nodes, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return page
	}
	converter := &markdownConverter{}
	converter.walk(nodes)
	return normalizeSpaces(converter.builder.String())
}

// markdownConverter accumulates the markdown of the nodes it walks.
type markdownConverter struct {
	builder strings.Builder
	// pre is the depth of <pre> elements: their text is kept as is.
	pre int
	// listDepth counts the open lists, to indent nested items.
	listDepth int
}

// dropped holds the elements whose content is not text a reader sees.
var dropped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Iframe: true, atom.Object: true, atom.Embed: true,
	atom.Template: true, atom.Head: true,
}

var headings = map[atom.Atom]int{
	atom.H1: 1, atom.H2: 2, atom.H3: 3, atom.H4: 4, atom.H5: 5, atom.H6: 6,
}

func (c *markdownConverter) walk(node *html.Node) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		c.convert(child)
	}
}

func (c *markdownConverter) convert(node *html.Node) {
	switch node.Type {
	case html.TextNode:
		text := node.Data
		if c.pre == 0 {
			text = collapseWhitespace(text)
		}
		c.builder.WriteString(text)
	case html.ElementNode:
		if dropped[node.DataAtom] {
			return
		}
		c.element(node)
	case html.CommentNode:
	}
}

func (c *markdownConverter) element(node *html.Node) {
	atomOf := node.DataAtom
	if level, ok := headings[atomOf]; ok {
		c.builder.WriteString("\n\n")
		c.builder.WriteString(strings.Repeat("#", level))
		c.builder.WriteString(" ")
		c.walk(node)
		c.builder.WriteString("\n\n")
		return
	}
	switch node.DataAtom {
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Nav, atom.Aside,
		atom.Blockquote, atom.Figcaption, atom.Figure, atom.Details, atom.Summary:
		c.builder.WriteString("\n\n")
		c.walk(node)
		c.builder.WriteString("\n\n")
	case atom.Br:
		c.builder.WriteString("\n")
	case atom.Hr:
		c.builder.WriteString("\n\n---\n\n")
	case atom.Pre:
		c.builder.WriteString("\n\n```\n")
		c.pre++
		c.walk(node)
		c.pre--
		c.builder.WriteString("\n```\n\n")
	case atom.Code:
		if c.pre == 0 {
			c.builder.WriteString("`")
			c.walk(node)
			c.builder.WriteString("`")
			return
		}
		c.walk(node)
	case atom.Em, atom.I:
		c.builder.WriteString("*")
		c.walk(node)
		c.builder.WriteString("*")
	case atom.Strong, atom.B:
		c.builder.WriteString("**")
		c.walk(node)
		c.builder.WriteString("**")
	case atom.Del, atom.S:
		c.builder.WriteString("~~")
		c.walk(node)
		c.builder.WriteString("~~")
	case atom.A:
		c.builder.WriteString("[")
		c.walk(node)
		c.builder.WriteString("]")
		if href, ok := attr(node, "href"); ok && href != "" {
			c.builder.WriteString("(" + href + ")")
		}
	case atom.Img:
		alt, _ := attr(node, "alt")
		src, _ := attr(node, "src")
		c.builder.WriteString("![")
		c.builder.WriteString(alt)
		c.builder.WriteString("](" + src + ")")
	case atom.Ul, atom.Ol:
		c.list(node, node.DataAtom == atom.Ol)
	case atom.Li:
		c.builder.WriteString("- ")
		c.walk(node)
		c.builder.WriteString("\n")
	case atom.Tr:
		c.builder.WriteString("\n")
		c.tableRow(node, true)
	case atom.Th, atom.Td:
		c.builder.WriteString(" ")
		c.walk(node)
		c.builder.WriteString(" |")
	case atom.Table:
		c.builder.WriteString("\n\n")
		c.walk(node)
		c.builder.WriteString("\n\n")
	case atom.Dl:
		c.builder.WriteString("\n\n")
		c.walk(node)
		c.builder.WriteString("\n\n")
	case atom.Dt:
		c.builder.WriteString("\n**")
		c.walk(node)
		c.builder.WriteString("**\n")
	case atom.Dd:
		c.builder.WriteString(": ")
		c.walk(node)
		c.builder.WriteString("\n")
	default:
		c.walk(node)
	}
}

// list writes the items of a list, indented by the lists above it.
func (c *markdownConverter) list(node *html.Node, ordered bool) {
	c.builder.WriteString("\n\n")
	c.listDepth++
	index := 1
	for item := node.FirstChild; item != nil; item = item.NextSibling {
		if item.Type != html.ElementNode || (item.DataAtom != atom.Li && item.DataAtom != atom.Dd) {
			continue
		}
		c.builder.WriteString(strings.Repeat("  ", c.listDepth-1))
		if ordered {
			c.builder.WriteString(itoa(index))
			c.builder.WriteString(". ")
			index++
		} else {
			c.builder.WriteString("- ")
		}
		c.walk(item)
		c.builder.WriteString("\n")
	}
	c.listDepth--
	c.builder.WriteString("\n")
}

// tableRow writes a row's cells, and the header separator after a row of <th>.
func (c *markdownConverter) tableRow(node *html.Node, header bool) {
	cells := 0
	for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type != html.ElementNode || (cell.DataAtom != atom.Th && cell.DataAtom != atom.Td) {
			continue
		}
		c.builder.WriteString("|")
		c.walk(cell)
		cells++
	}
	c.builder.WriteString(" |\n")
	if header && cells > 0 {
		c.builder.WriteString(strings.Repeat("| --- ", cells))
		c.builder.WriteString("|\n")
	}
}

func attr(node *html.Node, key string) (string, bool) {
	for _, attribute := range node.Attr {
		if attribute.Key == key {
			return attribute.Val, true
		}
	}
	return "", false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// collapseWhitespace turns runs of whitespace into one space, keeping a leading or trailing one so that words
// on both sides of an inline element stay apart.
func collapseWhitespace(text string) string {
	var b strings.Builder
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

// normalizeSpaces trims the lines outside code fences and collapses runs of blank lines into one.
func normalizeSpaces(markdown string) string {
	lines := strings.Split(markdown, "\n")
	var out []string
	blank := 0
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence && trimmed == "" {
			blank++
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			blank = 0
			out = append(out, trimmed)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		if len(out) > 0 && blank == 0 {
			// Two inline pieces that touched: a space joins them, as in the page.
			last := strings.TrimSpace(out[len(out)-1])
			if last != "" && isInline(last) && isInline(trimmed) {
				out[len(out)-1] = last + " " + trimmed
				continue
			}
		}
		blank = 0
		out = append(out, trimmed)
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// isInline reports whether a line is an inline piece (text, emphasis, link) rather than a block of its own.
func isInline(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{"#", "-", "|", "```", "---", "1.", "2.", "3.", "4.", "5.", "6.", "7.", "8.", "9."} {
		if strings.HasPrefix(trimmed, prefix) {
			return false
		}
	}
	return true
}
