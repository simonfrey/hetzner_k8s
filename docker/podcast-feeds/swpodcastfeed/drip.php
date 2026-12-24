<?php
// Newsletter drip feed for the Schwarz auf Weiß book reviews.
// The reviews are published on the blog with their original (past) episode dates and
// are kept out of the main blog feed. This feed releases them one at a time: an entry
// appears once its drip date has passed, with that date as pubDate, so Buttondown's
// RSS automation sees exactly one new item per week.
require_once __DIR__ . '/blogposts.php';

$now = new DateTimeImmutable('now', new DateTimeZone('UTC'));
$items = [];
foreach (loadBlogPosts() as $p) {
    if (empty($p['drip'])) {
        continue;
    }
    $drip = new DateTimeImmutable($p['drip'], new DateTimeZone('UTC'));
    if ($drip > $now) {
        continue;
    }
    $items[] = ['post' => $p, 'drip' => $drip];
}
usort($items, function ($a, $b) { return $b['drip'] <=> $a['drip']; });

$e = function ($s) { return htmlspecialchars($s, ENT_QUOTES | ENT_XML1, 'UTF-8'); };

header('content-type: application/rss+xml; charset=utf-8');
echo '<?xml version="1.0" encoding="UTF-8"?>' . "\n";
?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">
<channel>
<title>Book reviews by Simon Frey</title>
<link>https://simon-frey.com/blog/category/book-reviews/</link>
<atom:link href="https://swpodcastfeed.simon-frey.com/drip.php" rel="self" type="application/rss+xml"/>
<description>One book review a week from the Schwarz auf Weiß podcast archive.</description>
<language>en</language>
<?php foreach ($items as $it): $p = $it['post']; ?>
<item>
<title><?= $e($p['title']) ?></title>
<link><?= $e($p['url']) ?></link>
<guid isPermaLink="true"><?= $e($p['url']) ?></guid>
<pubDate><?= $it['drip']->format(DATE_RSS) ?></pubDate>
<description><?= $e('<p>' . $p['verdict'] . '</p><p><a href="' . $e($p['url']) . '">Read the full review</a></p>') ?></description>
</item>
<?php endforeach; ?>
<?php // Buttondown refuses to connect an empty feed, and items present when a feed is
      // connected are never emailed. This permanent item, older than every drip date,
      // keeps the feed connectable and is never sent. ?>
<item>
<title>About this feed</title>
<link>https://simon-frey.com/blog/category/book-reviews/</link>
<guid isPermaLink="false">swpodcast-drip-about</guid>
<pubDate>Thu, 24 Dec 2026 00:00:00 +0000</pubDate>
<description><?= $e('<p>One book review a week from the Schwarz auf Weiß podcast archive, starting January 2027.</p>') ?></description>
</item>
</channel>
</rss>
